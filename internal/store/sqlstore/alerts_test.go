package sqlstore

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestChecksAndIncidentsAreOrgScoped(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a, _ := s.CreateOrg(ctx, "A", "a")
	b, _ := s.CreateOrg(ctx, "B", "b")
	c, err := s.CreateCheck(ctx, Check{OrgID: a.ID, Name: "Shop", Kind: "http", Target: "https://shop.example", IntervalSeconds: 60,
		TimeoutSeconds: 10, HTTPMethod: "GET", ExpectedStatus: "200-399", FollowRedirects: true, FailuresToAlert: 2, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetCheck(ctx, b.ID, c.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("org B read org A's check: %v", err)
	}
	c.OrgID = b.ID
	if err := s.UpdateCheck(ctx, c); !errors.Is(err, ErrNotFound) {
		t.Errorf("org B updated org A's check: %v", err)
	}
	if err := s.DeleteCheck(ctx, b.ID, c.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("org B deleted org A's check: %v", err)
	}
	got, _ := s.GetCheck(ctx, a.ID, c.ID)
	if !got.FollowRedirects || got.Public || got.Target != "https://shop.example" {
		t.Errorf("round trip = %+v", got)
	}

	start := time.Unix(1700000000, 0)
	id, err := s.OpenIncident(ctx, a.ID, c.ID, start, "timeout")
	if err != nil {
		t.Fatal(err)
	}
	if open, _ := s.OpenIncidents(ctx); len(open) != 1 || open[0].ID != id {
		t.Fatalf("open incidents = %+v", open)
	}
	s.CloseIncident(ctx, id, start.Add(5*time.Minute))
	list, _ := s.ListIncidents(ctx, a.ID, c.ID, 10)
	if len(list) != 1 || list[0].EndedAt.Sub(list[0].StartedAt) != 5*time.Minute {
		t.Errorf("incidents = %+v", list)
	}
	if other, _ := s.ListIncidents(ctx, b.ID, 0, 10); len(other) != 0 {
		t.Errorf("org B sees incidents: %+v", other)
	}
}

func TestRulesChannelsAndDefaults(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a, _ := s.CreateOrg(ctx, "A", "a")
	b, _ := s.CreateOrg(ctx, "B", "b")
	if err := s.SeedDefaultRules(ctx); err != nil {
		t.Fatal(err)
	}
	rules, _ := s.ListRules(ctx, a.ID)
	if len(rules) != len(defaultRules) {
		t.Fatalf("org A has %d default rules", len(rules))
	}
	// Seeding is once per org: deleting a default rule sticks.
	s.DeleteRule(ctx, a.ID, rules[0].ID)
	s.SeedDefaultRules(ctx)
	if again, _ := s.ListRules(ctx, a.ID); len(again) != len(defaultRules)-1 {
		t.Errorf("defaults re-created: %d rules", len(again))
	}

	chA, _ := s.CreateChannel(ctx, Channel{OrgID: a.ID, Name: "TG", Kind: "telegram", Config: []byte("sealed")})
	chB, _ := s.CreateChannel(ctx, Channel{OrgID: b.ID, Name: "Other", Kind: "slack", Config: []byte("x")})
	r, err := s.CreateRule(ctx, Rule{OrgID: a.ID, Name: "Errors", Kind: "log", Config: `{"text":"Fatal"}`, Severity: "critical",
		Enabled: true, ChannelIDs: []int64{chA.ID, chB.ID}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetRule(ctx, a.ID, r.ID)
	if len(got.ChannelIDs) != 1 || got.ChannelIDs[0] != chA.ID {
		t.Errorf("channels = %v; another org's channel must not be linkable", got.ChannelIDs)
	}
	if _, err := s.GetChannel(ctx, b.ID, chA.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("org B read org A's channel: %v", err)
	}
	s.DeleteChannel(ctx, a.ID, chA.ID)
	if got, _ = s.GetRule(ctx, a.ID, r.ID); len(got.ChannelIDs) != 0 {
		t.Errorf("deleted channel still linked: %v", got.ChannelIDs)
	}
}

func TestAlertStateEventsAndSilences(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a, _ := s.CreateOrg(ctx, "A", "a")
	r, _ := s.CreateRule(ctx, Rule{OrgID: a.ID, Name: "CPU", Kind: "metric", Config: "{}", Severity: "warning", Enabled: true})
	now := time.Unix(1700000000, 0)
	st := AlertState{OrgID: a.ID, RuleID: r.ID, Instance: `host="web1"`, State: "pending", Since: now, Value: 95, HostID: 3}
	s.UpsertAlertState(ctx, st)
	st.State, st.FiredAt = "firing", now.Add(time.Minute)
	s.UpsertAlertState(ctx, st)
	states, _ := s.AlertStates(ctx, a.ID)
	if len(states) != 1 || states[0].State != "firing" || !states[0].FiredAt.Equal(now.Add(time.Minute)) || states[0].HostID != 3 {
		t.Fatalf("states = %+v", states)
	}
	s.DeleteAlertState(ctx, r.ID, st.Instance)
	if states, _ = s.AlertStates(ctx, 0); len(states) != 0 {
		t.Errorf("state not deleted")
	}

	for i, ev := range []string{"firing", "reminder", "resolved"} {
		s.AddAlertEvent(ctx, AlertEvent{OrgID: a.ID, RuleID: r.ID, RuleName: "CPU", Severity: "warning", Instance: "x", Event: ev, At: now.Add(time.Duration(i) * time.Minute)})
	}
	evs, _ := s.ListAlertEvents(ctx, a.ID, 0, 2)
	if len(evs) != 2 || evs[0].Event != "resolved" {
		t.Fatalf("events = %+v", evs)
	}
	older, _ := s.ListAlertEvents(ctx, a.ID, evs[1].ID, 10)
	if len(older) != 1 || older[0].Event != "firing" {
		t.Errorf("page 2 = %+v", older)
	}
	// Deleting the rule keeps its history (rule_id becomes NULL → 0).
	s.DeleteRule(ctx, a.ID, r.ID)
	if evs, _ = s.ListAlertEvents(ctx, a.ID, 0, 10); len(evs) != 3 || evs[0].RuleID != 0 {
		t.Errorf("history after rule delete = %+v", evs)
	}

	s.CreateSilence(ctx, Silence{OrgID: a.ID, HostID: 3, StartsAt: now, EndsAt: now.Add(time.Hour)})
	s.CreateSilence(ctx, Silence{OrgID: a.ID, StartsAt: now.Add(-2 * time.Hour), EndsAt: now.Add(-time.Hour)})
	if sl, _ := s.Silences(ctx, a.ID, now); len(sl) != 1 || sl[0].HostID != 3 {
		t.Errorf("active silences = %+v", sl)
	}
}

func TestStatusPage(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a, _ := s.CreateOrg(ctx, "Acme", "acme")
	if _, err := s.StatusPageBySlug(ctx, "acme"); !errors.Is(err, ErrNotFound) {
		t.Errorf("disabled page visible: %v", err)
	}
	s.SetStatusPage(ctx, a.ID, true, "Acme status")
	p, err := s.StatusPageBySlug(ctx, "ACME")
	if err != nil || p.OrgID != a.ID || p.Title != "Acme status" {
		t.Errorf("page = %+v %v", p, err)
	}
}

// TestMigration3AndDefaultsV2 simulates an org created before milestone 4:
// it has the v1 defaults; after upgrading it gets only the v2 rules, and
// existing rules, links and history survive the alert_rules rebuild.
func TestMigration3AndDefaultsV2(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a, _ := s.CreateOrg(ctx, "A", "a")
	// Pretend the org was seeded with v1 and has a linked channel + history.
	for _, d := range defaultRules {
		if d.version == 1 {
			r := d.rule
			r.OrgID, r.Enabled = a.ID, true
			s.CreateRule(ctx, r)
		}
	}
	s.db.ExecContext(ctx, `UPDATE orgs SET defaults_seeded = 1 WHERE id = ?`, a.ID)
	ch, _ := s.CreateChannel(ctx, Channel{OrgID: a.ID, Name: "c", Kind: "slack", Config: []byte("x")})
	rules, _ := s.ListRules(ctx, a.ID)
	r0 := rules[0]
	r0.ChannelIDs = []int64{ch.ID}
	s.UpdateRule(ctx, r0)
	s.AddAlertEvent(ctx, AlertEvent{OrgID: a.ID, RuleID: r0.ID, RuleName: r0.Name, Severity: "critical", Instance: "x", Event: "firing", At: time.Now()})

	// Re-run migration 3 explicitly (openTest already applied it to the
	// empty schema) to prove it is safe on populated tables.
	if err := s.runGoMigrationAgain(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.SeedDefaultRules(ctx); err != nil {
		t.Fatal(err)
	}
	rules, _ = s.ListRules(ctx, a.ID)
	if len(rules) != len(defaultRules) {
		t.Fatalf("rules after v2 seeding = %d, want %d", len(rules), len(defaultRules))
	}
	got, _ := s.GetRule(ctx, a.ID, r0.ID)
	if len(got.ChannelIDs) != 1 {
		t.Errorf("channel link lost in rebuild: %+v", got)
	}
	if evs, _ := s.ListAlertEvents(ctx, a.ID, 0, 10); len(evs) != 1 || evs[0].RuleID != r0.ID {
		t.Errorf("history lost in rebuild: %+v", evs)
	}
	// A new kind is now accepted by the table.
	if _, err := s.CreateRule(ctx, Rule{OrgID: a.ID, Name: "x", Kind: "apm", Config: "{}", Severity: "warning", Enabled: true}); err != nil {
		t.Errorf("apm rule rejected: %v", err)
	}
	// Deleting a rule still cascades to its links (foreign keys back on).
	s.DeleteRule(ctx, a.ID, r0.ID)
	var n int
	s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM rule_channels`).Scan(&n)
	if n != 0 {
		t.Errorf("rule_channels rows after delete = %d (foreign keys not re-enabled?)", n)
	}
}

// runGoMigrationAgain re-applies migration 3 for the test above.
func (s *Store) runGoMigrationAgain(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version = 3`); err != nil {
		return err
	}
	return s.runGoMigration(ctx, 3, rebuildAlertRules)
}
