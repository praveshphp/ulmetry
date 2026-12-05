package server

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/api"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// trialReminders emails the owners of orgs whose trial is ending: 30, 7
// and 1 day(s) before it ends, once each per trial end (extending a
// trial starts over). Without SMTP it does nothing; the dashboard banner
// still warns.
type trialReminders struct {
	store     *sqlstore.Store
	mail      func(to, subject, body string) error // nil = no SMTP
	publicURL string
	log       *slog.Logger
	now       func() time.Time
}

// reminderDays are the thresholds, largest first.
var reminderDays = []int{30, 7, 1}

// Run checks hourly until ctx is cancelled.
func (t *trialReminders) Run(ctx context.Context) {
	if t.mail == nil {
		return
	}
	timer := time.NewTimer(2 * time.Minute) // first run shortly after start
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			t.once(ctx)
			timer.Reset(time.Hour)
		}
	}
}

// once sends the reminders that are due now.
func (t *trialReminders) once(ctx context.Context) {
	now := t.now()
	orgs, err := t.store.TrialsEndingBefore(ctx, now, now.Add(time.Duration(reminderDays[0])*24*time.Hour))
	if err != nil {
		t.log.Warn("trial reminders", "err", err)
		return
	}
	offer, _ := t.store.Setting(ctx, api.SettingTrialOffer)
	for _, o := range orgs {
		threshold := dueThreshold(o, now)
		if threshold == 0 {
			continue
		}
		owners, err := t.store.OwnerEmails(ctx, o.OrgID)
		if err != nil {
			t.log.Warn("trial reminder owners", "org_id", o.OrgID, "err", err)
			continue
		}
		subject, body := t.message(o, now, offer)
		sent := 0
		for _, to := range owners {
			if err := t.mail(to, subject, body); err != nil {
				t.log.Warn("send trial reminder", "org_id", o.OrgID, "err", err)
				continue
			}
			sent++
		}
		// Recorded even if sending failed for some owners, so nobody gets
		// the same reminder every hour.
		if err := t.store.MarkTrialReminded(ctx, o.OrgID, o.TrialEndsAt, threshold); err != nil {
			t.log.Warn("mark trial reminder", "org_id", o.OrgID, "err", err)
		}
		t.log.Info("trial reminder", "org_id", o.OrgID, "days", threshold, "sent", sent)
	}
}

// dueThreshold returns the reminder to send now (30, 7 or 1), or 0. The
// 30-day one is skipped for orgs created in the last two days: a new
// sign-up shouldn't get "your trial ends" in its first hour.
func dueThreshold(o sqlstore.TrialOrg, now time.Time) int {
	left := daysLeft(o.TrialEndsAt, now)
	threshold := 0
	for _, d := range reminderDays {
		if left <= d {
			threshold = d
		}
	}
	if threshold == 0 {
		return 0
	}
	if threshold == reminderDays[0] && now.Sub(o.CreatedAt) < 48*time.Hour {
		return 0
	}
	sameTrial := o.RemindedFor.Equal(o.TrialEndsAt)
	if sameTrial && o.RemindedDays > 0 && o.RemindedDays <= threshold {
		return 0 // this one (or a later one) was sent already
	}
	return threshold
}

// daysLeft rounds up: 1.2 days left is "2 days".
func daysLeft(ends, now time.Time) int {
	return int(math.Ceil(ends.Sub(now).Hours() / 24))
}

func (t *trialReminders) message(o sqlstore.TrialOrg, now time.Time, offer string) (string, string) {
	left := daysLeft(o.TrialEndsAt, now)
	when := fmt.Sprintf("in %d days", left)
	if left <= 1 {
		when = "within a day"
	}
	link := "Settings → Billing in the dashboard"
	if t.publicURL != "" {
		link = strings.TrimRight(t.publicURL, "/") + "/settings/billing"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Hello,\n\nThe free trial of %q on Ulmetry ends %s, on %s UTC.\n\n", o.Name, when, o.TrialEndsAt.UTC().Format("2 January 2006 15:04"))
	b.WriteString("After that, new data from your servers, apps and checks is no longer accepted until you choose a plan. ")
	b.WriteString("Your existing data stays readable for its retention period.\n\n")
	fmt.Fprintf(&b, "Choose a plan: %s\n", link)
	if offer != "" {
		fmt.Fprintf(&b, "\n%s\n", offer)
	}
	b.WriteString("\nYou get this email because you own this organisation.\n")
	return fmt.Sprintf("Your Ulmetry trial ends %s", when), b.String()
}
