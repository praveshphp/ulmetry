package server

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/api"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func TestDueOnboardingStep(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	h := time.Hour
	for _, c := range []struct {
		age    time.Duration
		mailed int
		want   int
	}{
		{20 * h, 0, 0}, {25 * h, 0, 1}, {25 * h, 1, 0}, {50 * h, 1, 0},
		{97 * h, 1, 2}, {97 * h, 0, 2}, // a missed first email: only the latest
		{97 * h, 2, 0},
	} {
		o := sqlstore.OnboardingOrg{CreatedAt: now.Add(-c.age), Mailed: c.mailed}
		if got := dueOnboardingStep(o, now); got != c.want {
			t.Errorf("age %v mailed %d: got %d, want %d", c.age, c.mailed, got, c.want)
		}
	}
}

func TestOnboardingEmails(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.Open(ctx, filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_, org, _ := store.Signup(ctx, sqlstore.NewUser{Email: "new@example.com", Password: "long-password", Verified: true}, "New Co")
	store.SetSignupSource(ctx, org.ID, sqlstore.SourceDirect)

	type mail struct{ to, subject, body string }
	var sent []mail
	clock := time.Now().Add(25 * time.Hour) // a day after the sign-up
	o := &onboarding{store: store, publicURL: "https://app.example.com", log: slog.New(slog.DiscardHandler),
		now:  func() time.Time { return clock },
		mail: func(to, s, b string) error { sent = append(sent, mail{to, s, b}); return nil }}

	o.once(ctx)
	if len(sent) != 0 {
		t.Fatal("sent while switched off")
	}
	store.SetSetting(ctx, api.SettingOnboarding, "1")
	o.once(ctx)
	if len(sent) != 1 || sent[0].to != "new@example.com" || !strings.Contains(sent[0].body, "https://app.example.com/setup") || strings.Contains(sent[0].body, "/docs/agents") {
		t.Fatalf("first email = %+v", sent)
	}
	o.once(ctx) // same hour: nothing new
	if len(sent) != 1 {
		t.Fatalf("sent twice: %d", len(sent))
	}
	store.SetSetting(ctx, api.SettingDocsPublic, "1")
	clock = clock.Add(3 * 24 * time.Hour) // day 4
	o.once(ctx)
	if len(sent) != 2 || sent[1].subject != "Need a hand connecting your first server?" || !strings.Contains(sent[1].body, "/docs/agents") {
		t.Fatalf("second email = %+v", sent[len(sent)-1])
	}
	clock = clock.Add(2 * 24 * time.Hour)
	o.once(ctx)
	if len(sent) != 2 {
		t.Error("more than two emails")
	}
}
