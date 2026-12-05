package server

import (
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/scrub"
	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
)

func TestDueThreshold(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	old := now.Add(-90 * 24 * time.Hour)
	day := 24 * time.Hour
	cases := []struct {
		name string
		o    sqlstore.TrialOrg
		want int
	}{
		{"far away", sqlstore.TrialOrg{CreatedAt: old, TrialEndsAt: now.Add(40 * day)}, 0},
		{"30 days", sqlstore.TrialOrg{CreatedAt: old, TrialEndsAt: now.Add(29 * day)}, 30},
		{"new sign-up skips the 30-day one", sqlstore.TrialOrg{CreatedAt: now.Add(-time.Hour), TrialEndsAt: now.Add(30 * day)}, 0},
		{"30 sent, not 7 yet", sqlstore.TrialOrg{CreatedAt: old, TrialEndsAt: now.Add(20 * day), RemindedFor: now.Add(20 * day), RemindedDays: 30}, 0},
		{"7 days", sqlstore.TrialOrg{CreatedAt: old, TrialEndsAt: now.Add(6 * day), RemindedFor: now.Add(6 * day), RemindedDays: 30}, 7},
		{"7 sent", sqlstore.TrialOrg{CreatedAt: old, TrialEndsAt: now.Add(6 * day), RemindedFor: now.Add(6 * day), RemindedDays: 7}, 0},
		{"last day", sqlstore.TrialOrg{CreatedAt: old, TrialEndsAt: now.Add(10 * time.Hour), RemindedFor: now.Add(10 * time.Hour), RemindedDays: 7}, 1},
		{"extended trial starts over", sqlstore.TrialOrg{CreatedAt: old, TrialEndsAt: now.Add(5 * day), RemindedFor: now.Add(-day), RemindedDays: 1}, 7},
	}
	for _, c := range cases {
		if got := dueThreshold(c.o, now); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

func TestScrubHooks(t *testing.T) {
	flags := func(org int64) int {
		if org == 1 {
			return scrub.Emails | scrub.IPs
		}
		return 0
	}
	recs := []logstore.Record{{Entry: logstore.Entry{Msg: "login ann@example.com from 10.1.2.3",
		Fields: []logstore.Field{{Key: "client", Value: "10.1.2.3"}, {Key: "trace_id", Value: "1.2.3.4"}}}}}
	scrubLogs(flags)(2, recs)
	if recs[0].Entry.Msg != "login ann@example.com from 10.1.2.3" {
		t.Fatal("org without scrubbing was changed")
	}
	scrubLogs(flags)(1, recs)
	e := recs[0].Entry
	if e.Msg != "login [email] from [ip]" || e.Fields[0].Value != "[ip]" || e.Fields[1].Value != "1.2.3.4" {
		t.Errorf("scrubbed = %+v", e)
	}

	spans := []tracestore.Span{{Name: "GET /u/:id", StatusMsg: "user bob@x.io failed",
		Attrs:  []tracestore.Attr{{Key: "http.url", Value: "/u?e=bob@x.io"}, {Key: "http.route", Value: "/u/a@b.co"}},
		Events: []tracestore.Event{{Name: "exception", Attrs: []tracestore.Attr{{Key: "message", Value: "from 10.0.0.9"}}}}}}
	scrubSpans(flags)(1, spans)
	s := spans[0]
	if s.StatusMsg != "user [email] failed" || s.Attrs[0].Value != "/u?e=[email]" || s.Attrs[1].Value != "/u/a@b.co" ||
		s.Events[0].Attrs[0].Value != "from [ip]" || s.Name != "GET /u/:id" {
		t.Errorf("span = %+v", s)
	}
}
