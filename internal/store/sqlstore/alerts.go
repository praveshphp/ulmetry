package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Channel is a notification destination. Config is encrypted JSON; only
// internal/alert decrypts it.
type Channel struct {
	ID        int64
	OrgID     int64
	Name      string
	Kind      string // telegram, email, slack, discord, webhook
	Config    []byte
	CreatedAt time.Time
}

// Rule is an alert rule. Config is plain JSON whose shape depends on Kind.
type Rule struct {
	ID            int64
	OrgID         int64
	Name          string
	Kind          string // metric, host_down, log, uptime, tls
	Config        string
	ForSeconds    int // condition must hold this long before firing
	RepeatSeconds int // reminder interval while firing (0 = none)
	Severity      string
	Enabled       bool
	ChannelIDs    []int64
	CreatedAt     time.Time
}

// AlertState is a pending or firing instance of a rule.
type AlertState struct {
	OrgID        int64
	RuleID       int64
	Instance     string // e.g. `host="web1",mountpoint="/"` or "check=5"
	State        string // pending, firing
	Since        time.Time
	FiredAt      time.Time
	LastNotified time.Time
	Value        float64
	Summary      string
	HostID       int64 // for host silences (0 if not host-specific)
}

// AlertEvent is one entry of the alert history.
type AlertEvent struct {
	ID       int64
	OrgID    int64
	RuleID   int64
	RuleName string
	Severity string
	Instance string
	Event    string // firing, resolved, reminder
	At       time.Time
	Value    float64
	Summary  string
	Silenced bool
}

// Silence mutes notifications for a rule and/or host (0 = any) in a window.
type Silence struct {
	ID        int64
	OrgID     int64
	RuleID    int64
	HostID    int64
	Reason    string
	StartsAt  time.Time
	EndsAt    time.Time
	CreatedBy string
}

// ---- channels ----

func (s *Store) CreateChannel(ctx context.Context, c Channel) (Channel, error) {
	c.CreatedAt = time.Now().Truncate(time.Second)
	res, err := s.db.ExecContext(ctx, `INSERT INTO channels (org_id, name, kind, config, created_at) VALUES (?, ?, ?, ?, ?)`,
		c.OrgID, c.Name, c.Kind, c.Config, c.CreatedAt.Unix())
	if err != nil {
		return c, err
	}
	c.ID, err = res.LastInsertId()
	return c, err
}

func (s *Store) UpdateChannel(ctx context.Context, c Channel) error {
	res, err := s.db.ExecContext(ctx, `UPDATE channels SET name = ?, config = ? WHERE id = ? AND org_id = ?`,
		c.Name, c.Config, c.ID, c.OrgID)
	return affectedOne(res, err)
}

func (s *Store) DeleteChannel(ctx context.Context, orgID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM channels WHERE id = ? AND org_id = ?`, id, orgID)
	return affectedOne(res, err)
}

func (s *Store) GetChannel(ctx context.Context, orgID, id int64) (Channel, error) {
	var c Channel
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT id, org_id, name, kind, config, created_at FROM channels WHERE id = ? AND org_id = ?`,
		id, orgID).Scan(&c.ID, &c.OrgID, &c.Name, &c.Kind, &c.Config, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	c.CreatedAt = time.Unix(created, 0)
	return c, err
}

func (s *Store) ListChannels(ctx context.Context, orgID int64) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, org_id, name, kind, config, created_at FROM channels
		WHERE org_id = ? ORDER BY name COLLATE NOCASE LIMIT 1000`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Channel
	for rows.Next() {
		var c Channel
		var created int64
		if err := rows.Scan(&c.ID, &c.OrgID, &c.Name, &c.Kind, &c.Config, &created); err != nil {
			return nil, err
		}
		c.CreatedAt = time.Unix(created, 0)
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---- rules ----

const ruleColumns = `id, org_id, name, kind, config, for_seconds, repeat_seconds, severity, enabled, created_at`

// CreateRule inserts r with its channel links.
func (s *Store) CreateRule(ctx context.Context, r Rule) (Rule, error) {
	r.CreatedAt = time.Now().Truncate(time.Second)
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO alert_rules (org_id, name, kind, config, for_seconds, repeat_seconds,
			severity, enabled, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.OrgID, r.Name, r.Kind, r.Config, r.ForSeconds, r.RepeatSeconds, r.Severity, b2i(r.Enabled), r.CreatedAt.Unix())
		if err != nil {
			return err
		}
		if r.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		return setRuleChannels(ctx, tx, r.OrgID, r.ID, r.ChannelIDs)
	})
	return r, err
}

// UpdateRule saves r and replaces its channel links.
func (s *Store) UpdateRule(ctx context.Context, r Rule) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE alert_rules SET name = ?, kind = ?, config = ?, for_seconds = ?,
			repeat_seconds = ?, severity = ?, enabled = ? WHERE id = ? AND org_id = ?`,
			r.Name, r.Kind, r.Config, r.ForSeconds, r.RepeatSeconds, r.Severity, b2i(r.Enabled), r.ID, r.OrgID)
		if err := affectedOne(res, err); err != nil {
			return err
		}
		return setRuleChannels(ctx, tx, r.OrgID, r.ID, r.ChannelIDs)
	})
}

// setRuleChannels links a rule to channels — only channels of the same org.
func setRuleChannels(ctx context.Context, tx *sql.Tx, orgID, ruleID int64, ids []int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM rule_channels WHERE rule_id = ?`, ruleID); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO rule_channels (rule_id, channel_id)
			SELECT ?, id FROM channels WHERE id = ? AND org_id = ?`, ruleID, id, orgID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) DeleteRule(ctx context.Context, orgID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM alert_rules WHERE id = ? AND org_id = ?`, id, orgID)
	return affectedOne(res, err)
}

func (s *Store) GetRule(ctx context.Context, orgID, id int64) (Rule, error) {
	rules, err := s.queryRules(ctx, `SELECT `+ruleColumns+` FROM alert_rules WHERE id = ? AND org_id = ?`, id, orgID)
	if err != nil {
		return Rule{}, err
	}
	if len(rules) == 0 {
		return Rule{}, ErrNotFound
	}
	return rules[0], nil
}

func (s *Store) ListRules(ctx context.Context, orgID int64) ([]Rule, error) {
	return s.queryRules(ctx, `SELECT `+ruleColumns+` FROM alert_rules WHERE org_id = ? ORDER BY name COLLATE NOCASE LIMIT 1000`, orgID)
}

// EnabledRules returns the enabled rules of every org (for the engine).
func (s *Store) EnabledRules(ctx context.Context) ([]Rule, error) {
	// Suspended orgs are skipped: no evaluation, no notifications.
	return s.queryRules(ctx, `SELECT `+ruleColumns+` FROM alert_rules WHERE enabled = 1 AND org_id IN (SELECT id FROM orgs WHERE suspended_at = 0)`)
}

func (s *Store) queryRules(ctx context.Context, q string, args ...any) ([]Rule, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	var out []Rule
	idx := map[int64]int{}
	for rows.Next() {
		var r Rule
		var enabled int
		var created int64
		if err := rows.Scan(&r.ID, &r.OrgID, &r.Name, &r.Kind, &r.Config, &r.ForSeconds, &r.RepeatSeconds,
			&r.Severity, &enabled, &created); err != nil {
			rows.Close()
			return nil, err
		}
		r.Enabled, r.CreatedAt = enabled == 1, time.Unix(created, 0)
		idx[r.ID] = len(out)
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	// Attach channel ids in one query.
	links, err := s.db.QueryContext(ctx, `SELECT rule_id, channel_id FROM rule_channels`)
	if err != nil {
		return nil, err
	}
	defer links.Close()
	for links.Next() {
		var rid, cid int64
		if err := links.Scan(&rid, &cid); err != nil {
			return nil, err
		}
		if i, ok := idx[rid]; ok {
			out[i].ChannelIDs = append(out[i].ChannelIDs, cid)
		}
	}
	return out, links.Err()
}

// ---- alert states and history ----

func (s *Store) UpsertAlertState(ctx context.Context, a AlertState) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO alert_states (org_id, rule_id, instance, state, since, fired_at,
		last_notified, value, summary, host_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (rule_id, instance) DO UPDATE SET state = excluded.state, since = excluded.since,
		fired_at = excluded.fired_at, last_notified = excluded.last_notified, value = excluded.value,
		summary = excluded.summary, host_id = excluded.host_id`,
		a.OrgID, a.RuleID, a.Instance, a.State, a.Since.Unix(), unixOrZero(a.FiredAt), unixOrZero(a.LastNotified),
		a.Value, a.Summary, a.HostID)
	return err
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func timeOrZero(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(v, 0)
}

func (s *Store) DeleteAlertState(ctx context.Context, ruleID int64, instance string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM alert_states WHERE rule_id = ? AND instance = ?`, ruleID, instance)
	return err
}

// AlertStates returns pending/firing alerts: of one org, or all (orgID 0).
func (s *Store) AlertStates(ctx context.Context, orgID int64) ([]AlertState, error) {
	q := `SELECT org_id, rule_id, instance, state, since, fired_at, last_notified, value, summary, host_id FROM alert_states`
	var args []any
	if orgID > 0 {
		q += ` WHERE org_id = ?`
		args = append(args, orgID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY since DESC LIMIT 10000`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertState
	for rows.Next() {
		var a AlertState
		var since, fired, notified int64
		if err := rows.Scan(&a.OrgID, &a.RuleID, &a.Instance, &a.State, &since, &fired, &notified, &a.Value, &a.Summary, &a.HostID); err != nil {
			return nil, err
		}
		a.Since, a.FiredAt, a.LastNotified = time.Unix(since, 0), timeOrZero(fired), timeOrZero(notified)
		out = append(out, a)
	}
	return out, rows.Err()
}

// AddAlertEvent appends to the history and returns the event id.
func (s *Store) AddAlertEvent(ctx context.Context, e AlertEvent) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO alert_events (org_id, rule_id, rule_name, severity, instance, event,
		at, value, summary, silenced) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.OrgID, e.RuleID, e.RuleName, e.Severity, e.Instance, e.Event, e.At.Unix(), e.Value, e.Summary, b2i(e.Silenced))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListAlertEvents returns org's history newest first; before > 0 pages.
func (s *Store) ListAlertEvents(ctx context.Context, orgID, before int64, limit int) ([]AlertEvent, error) {
	if before <= 0 {
		before = 1 << 62
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, org_id, COALESCE(rule_id, 0), rule_name, severity, instance, event,
		at, value, summary, silenced FROM alert_events WHERE org_id = ? AND id < ? ORDER BY id DESC LIMIT ?`,
		orgID, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertEvent
	for rows.Next() {
		var e AlertEvent
		var at int64
		var sil int
		if err := rows.Scan(&e.ID, &e.OrgID, &e.RuleID, &e.RuleName, &e.Severity, &e.Instance, &e.Event, &at, &e.Value, &e.Summary, &sil); err != nil {
			return nil, err
		}
		e.At, e.Silenced = time.Unix(at, 0), sil == 1
		out = append(out, e)
	}
	return out, rows.Err()
}

// AddNotification records one delivery attempt result.
func (s *Store) AddNotification(ctx context.Context, orgID, channelID, eventID int64, status, errMsg string, attempts int) error {
	var ev any = eventID
	if eventID == 0 {
		ev = nil // test messages have no event
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO notifications (org_id, channel_id, event_id, status, error, attempts, at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, orgID, channelID, ev, status, errMsg, attempts, time.Now().Unix())
	return err
}

// ---- silences ----

func (s *Store) CreateSilence(ctx context.Context, sl Silence) (Silence, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO silences (org_id, rule_id, host_id, reason, starts_at, ends_at, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, sl.OrgID, sl.RuleID, sl.HostID, sl.Reason, sl.StartsAt.Unix(), sl.EndsAt.Unix(), sl.CreatedBy)
	if err != nil {
		return sl, err
	}
	sl.ID, err = res.LastInsertId()
	return sl, err
}

func (s *Store) DeleteSilence(ctx context.Context, orgID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM silences WHERE id = ? AND org_id = ?`, id, orgID)
	return affectedOne(res, err)
}

// Silences returns silences ending after `after`: of one org, or all (0).
func (s *Store) Silences(ctx context.Context, orgID int64, after time.Time) ([]Silence, error) {
	q := `SELECT id, org_id, rule_id, host_id, reason, starts_at, ends_at, created_by FROM silences WHERE ends_at > ?`
	args := []any{after.Unix()}
	if orgID > 0 {
		q += ` AND org_id = ?`
		args = append(args, orgID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY starts_at LIMIT 10000`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Silence
	for rows.Next() {
		var sl Silence
		var start, end int64
		if err := rows.Scan(&sl.ID, &sl.OrgID, &sl.RuleID, &sl.HostID, &sl.Reason, &start, &end, &sl.CreatedBy); err != nil {
			return nil, err
		}
		sl.StartsAt, sl.EndsAt = time.Unix(start, 0), time.Unix(end, 0)
		out = append(out, sl)
	}
	return out, rows.Err()
}

// ---- status page ----

// StatusPage is an org's public status page settings.
type StatusPage struct {
	OrgID   int64
	Slug    string
	Enabled bool
	Title   string
}

func (s *Store) GetStatusPage(ctx context.Context, orgID int64) (StatusPage, error) {
	p := StatusPage{OrgID: orgID}
	var en int
	err := s.db.QueryRowContext(ctx, `SELECT slug, status_page, status_title FROM orgs WHERE id = ?`, orgID).Scan(&p.Slug, &en, &p.Title)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	p.Enabled = en == 1
	return p, err
}

func (s *Store) SetStatusPage(ctx context.Context, orgID int64, enabled bool, title string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE orgs SET status_page = ?, status_title = ? WHERE id = ?`, b2i(enabled), title, orgID)
	return affectedOne(res, err)
}

// StatusPageBySlug finds an enabled status page (for the public URL).
func (s *Store) StatusPageBySlug(ctx context.Context, slug string) (StatusPage, error) {
	p := StatusPage{Slug: slug, Enabled: true}
	err := s.db.QueryRowContext(ctx, `SELECT id, status_title FROM orgs WHERE slug = ? AND status_page = 1`,
		strings.ToLower(slug)).Scan(&p.OrgID, &p.Title)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// ---- default rules ----

// defaultRule is a rule every org gets, introduced in a defaults version.
type defaultRule struct {
	version int
	rule    Rule
}

// defaultRules are created for every org so alerting works out of the box
// (notifications start once a channel is attached). Each org records the
// highest version it has received (orgs.defaults_seeded), so rules added
// in a later version reach existing orgs exactly once, and deleting a
// default rule is permanent.
var defaultRules = []defaultRule{
	{1, Rule{Name: "Host down", Kind: "host_down", Config: `{"minutes":2}`, Severity: "critical"}},
	{1, Rule{Name: "High CPU", Kind: "metric", Config: `{"metric":"system_cpu_usage_percent","op":">","threshold":90}`, ForSeconds: 300, Severity: "warning"}},
	{1, Rule{Name: "Memory almost full", Kind: "metric", Config: `{"metric":"system_memory_used_percent","op":">","threshold":90}`, ForSeconds: 300, Severity: "warning"}},
	{1, Rule{Name: "Disk almost full", Kind: "metric", Config: `{"metric":"system_filesystem_used_percent","op":">","threshold":90}`, ForSeconds: 300, Severity: "critical"}},
	{1, Rule{Name: "Uptime check down", Kind: "uptime", Config: `{}`, Severity: "critical"}},
	{1, Rule{Name: "TLS certificate expiring", Kind: "tls", Config: `{"days":14}`, RepeatSeconds: 86400, Severity: "warning"}},
	// Version 2 (milestone 4): containers and access-log APM.
	{2, Rule{Name: "Container restarting", Kind: "container", Config: `{"metric":"restarts","threshold":3,"window_minutes":10}`, Severity: "critical"}},
	{2, Rule{Name: "High error rate", Kind: "apm", Config: `{"metric":"error_rate","op":">","threshold":5,"min_rps":0.1}`, ForSeconds: 300, Severity: "warning"}},
}

func defaultsVersion() int {
	v := 0
	for _, d := range defaultRules {
		v = max(v, d.version)
	}
	return v
}

// SeedDefaultRules gives every org the default rules it hasn't received.
func (s *Store) SeedDefaultRules(ctx context.Context) error {
	latest := defaultsVersion()
	rows, err := s.db.QueryContext(ctx, `SELECT id, defaults_seeded FROM orgs WHERE defaults_seeded < ?`, latest)
	if err != nil {
		return err
	}
	type orgVersion struct{ id, version int64 }
	var orgs []orgVersion
	for rows.Next() {
		var o orgVersion
		if err := rows.Scan(&o.id, &o.version); err != nil {
			rows.Close()
			return err
		}
		orgs = append(orgs, o)
	}
	rows.Close()
	for _, o := range orgs {
		for _, d := range defaultRules {
			if int64(d.version) <= o.version {
				continue
			}
			r := d.rule
			r.OrgID, r.Enabled = o.id, true
			if _, err := s.CreateRule(ctx, r); err != nil {
				return err
			}
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE orgs SET defaults_seeded = ? WHERE id = ?`, latest, o.id); err != nil {
			return err
		}
	}
	return nil
}
