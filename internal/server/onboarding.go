package server

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/api"
	"github.com/praveshphp/ulmetry/internal/site"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// onboarding emails the owners of new sign-ups that haven't connected a
// server or added an uptime check: a first note a day after sign-up and a
// second one after four days. It runs only when the super-admin turned it
// on (Admin → Launch) and SMTP is set up. Orgs older than 8 days are never
// emailed, so switching it on doesn't write to old sign-ups.
type onboarding struct {
	store     *sqlstore.Store
	mail      func(to, subject, body string) error // nil = no SMTP
	publicURL string
	log       *slog.Logger
	now       func() time.Time
}

// onboardingSteps: email n goes out once the org is at least after old.
var onboardingSteps = []time.Duration{24 * time.Hour, 4 * 24 * time.Hour}

const onboardingMaxAge = 8 * 24 * time.Hour

// Run checks hourly until ctx is cancelled.
func (o *onboarding) Run(ctx context.Context) {
	if o.mail == nil {
		return
	}
	timer := time.NewTimer(3 * time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			o.once(ctx)
			timer.Reset(time.Hour)
		}
	}
}

func (o *onboarding) once(ctx context.Context) {
	if on, _ := o.store.Setting(ctx, api.SettingOnboarding); on != "1" {
		return
	}
	v, _ := o.store.Setting(ctx, site.SettingKey)
	demo := site.ParseContent(v).DemoOrg
	docsPublic, _ := o.store.Setting(ctx, api.SettingDocsPublic)
	now := o.now()
	orgs, err := o.store.OrgsWithoutData(ctx, now.Add(-onboardingMaxAge), now.Add(-onboardingSteps[0]), len(onboardingSteps), demo)
	if err != nil {
		o.log.Warn("onboarding emails", "err", err)
		return
	}
	for _, org := range orgs {
		step := dueOnboardingStep(org, now)
		if step == 0 {
			continue
		}
		owners, err := o.store.OwnerEmails(ctx, org.OrgID)
		if err != nil {
			o.log.Warn("onboarding owners", "org_id", org.OrgID, "err", err)
			continue
		}
		subject, body := o.message(org, step, docsPublic == "1")
		sent := 0
		for _, to := range owners {
			if err := o.mail(to, subject, body); err != nil {
				o.log.Warn("send onboarding email", "org_id", org.OrgID, "err", err)
				continue
			}
			sent++
		}
		// Recorded even when sending failed, so nobody gets it every hour.
		if err := o.store.MarkOnboardMailed(ctx, org.OrgID, step); err != nil {
			o.log.Warn("mark onboarding email", "org_id", org.OrgID, "err", err)
		}
		o.log.Info("onboarding email", "org_id", org.OrgID, "step", step, "sent", sent)
	}
}

// dueOnboardingStep returns the email to send now (1 or 2), or 0. An org
// that missed the first one (e.g. the server was down) gets only the
// latest that is due, never two at once.
func dueOnboardingStep(org sqlstore.OnboardingOrg, now time.Time) int {
	age := now.Sub(org.CreatedAt)
	step := 0
	for i, after := range onboardingSteps {
		if age >= after {
			step = i + 1
		}
	}
	if step <= org.Mailed {
		return 0
	}
	return step
}

func (o *onboarding) message(org sqlstore.OnboardingOrg, step int, docsPublic bool) (string, string) {
	base := strings.TrimRight(o.publicURL, "/")
	setup, help := "Setup in the dashboard", ""
	if base != "" {
		setup = base + "/setup"
		if docsPublic {
			help = base + "/docs/agents"
		}
	}
	var b strings.Builder
	b.WriteString("Hello,\n\n")
	if step == 1 {
		fmt.Fprintf(&b, "Thanks for creating %q on Ulmetry. Nothing is sending data to it yet, so here is the quickest way to see your first server.\n\n", org.Name)
	} else {
		fmt.Fprintf(&b, "%q on Ulmetry still has no servers or uptime checks. If something got in the way, this may help.\n\n", org.Name)
	}
	fmt.Fprintf(&b, "1. Open %s and copy the install command.\n", setup)
	b.WriteString("2. Replace ulm_YOUR_KEY in it with an ingest key from Settings → API keys (create one there if you have none).\n")
	b.WriteString("3. Run it on a Linux server with sudo. The server appears in the dashboard within 10 seconds.\n\n")
	b.WriteString("No server to install on? You can also add an uptime check for a website under Uptime, or install the WordPress plugin from Setup.\n\n")
	if help != "" {
		fmt.Fprintf(&b, "Step-by-step guide with screenshots: %s\n\n", help)
	}
	if step == 1 {
		b.WriteString("If you have already set things up another way, you can ignore this email.\n")
	} else {
		b.WriteString("This is the last reminder we send about it.\n")
	}
	b.WriteString("\nYou get this email because you own this organisation.\n")
	subject := "Connect your first server to Ulmetry"
	if step == 2 {
		subject = "Need a hand connecting your first server?"
	}
	return subject, b.String()
}
