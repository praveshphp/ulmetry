package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/license"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// GracePeriod is how long an org may stay past due before it is suspended.
const GracePeriod = 7 * 24 * time.Hour

// SuspendReason marks suspensions made by billing, so a later payment can
// lift them (and only them).
const SuspendReason = "payment failed: update the card under Settings → Billing"

// ErrDisabled: Stripe isn't configured on this server.
var ErrDisabled = errors.New("billing is not set up on this server")

// Service is the billing logic. A nil Client means billing is off.
type Service struct {
	Store         *sqlstore.Store
	Client        *Client
	WebhookSecret string
	// Changed is called after a webhook changed an org's plan or status,
	// so caches (quotas, sessions) pick it up at once.
	Changed func(ctx context.Context)
	// Issuer reads the self-hosted offer (licence prices); nil = licences not sold.
	Issuer *license.Issuer
	Log    *slog.Logger
	Now    func() time.Time
}

// Enabled reports whether Stripe is configured.
func (s *Service) Enabled() bool { return s != nil && s.Client != nil }

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// meterSet is the three usage meters, made once per Stripe account.
type meterSet struct {
	Hosts  meter `json:"hosts"`
	LogMiB meter `json:"log_mib"`
	SpansK meter `json:"spans_k"`
}

type meter struct {
	ID    string `json:"id"`
	Event string `json:"event"`
}

const metersSetting = "stripe_meters"

// meters returns the meters, creating them on first use.
func (s *Service) meters(ctx context.Context) (meterSet, error) {
	var m meterSet
	if raw, err := s.Store.Setting(ctx, metersSetting); err != nil {
		return m, err
	} else if raw != "" {
		if err := json.Unmarshal([]byte(raw), &m); err == nil && m.Hosts.ID != "" && m.LogMiB.ID != "" && m.SpansK.ID != "" {
			return m, nil
		}
	}
	// Hosts: the last value reported in the month (a daily count of active
	// hosts). Logs and spans: the sum of daily amounts.
	specs := []struct {
		dst                    *meter
		name, event, aggregate string
	}{
		{&m.Hosts, "Ulmetry hosts", "ulmetry_hosts", "last"},
		{&m.LogMiB, "Ulmetry log MiB", "ulmetry_log_mib", "sum"},
		{&m.SpansK, "Ulmetry thousand spans", "ulmetry_spans_k", "sum"},
	}
	for _, sp := range specs {
		id, err := s.Client.CreateMeter(ctx, sp.name, sp.event, sp.aggregate)
		if err != nil {
			return m, fmt.Errorf("create meter %s: %w", sp.event, err)
		}
		*sp.dst = meter{ID: id, Event: sp.event}
	}
	raw, _ := json.Marshal(m)
	return m, s.Store.SetSetting(ctx, metersSetting, string(raw))
}

// Checkout returns a Stripe Checkout URL for moving org to a paid plan.
func (s *Service) Checkout(ctx context.Context, orgID, planID int64, email, successURL, cancelURL string) (string, error) {
	if !s.Enabled() {
		return "", ErrDisabled
	}
	p, err := s.Store.GetPlan(ctx, planID)
	if err != nil {
		return "", err
	}
	if !p.Paid() {
		return "", errors.New("this plan has no price: ask the administrator to move your organisation")
	}
	if err := s.SyncPlan(ctx, p); err != nil { // make sure its prices exist
		return "", err
	}
	if p, err = s.Store.GetPlan(ctx, planID); err != nil {
		return "", err
	}
	customer, err := s.customer(ctx, orgID, email)
	if err != nil {
		return "", err
	}
	pp := parsePrices(p.StripePrices)
	params := CheckoutParams{Customer: customer, OrgID: orgID, PlanID: planID, Metered: pp.metered(), SuccessURL: successURL, CancelURL: cancelURL}
	if pp.Flat != nil {
		params.FlatPrice = pp.Flat.ID
	}
	return s.Client.CreateCheckout(ctx, params)
}

// customer returns the org's Stripe customer, creating it on first use.
func (s *Service) customer(ctx context.Context, orgID int64, email string) (string, error) {
	b, err := s.Store.GetBilling(ctx, orgID)
	if err != nil {
		return "", err
	}
	if b.Customer != "" {
		return b.Customer, nil
	}
	o, err := s.Store.GetOrg(ctx, orgID)
	if err != nil {
		return "", err
	}
	id, err := s.Client.CreateCustomer(ctx, email, o.Name, orgID)
	if err != nil {
		return "", err
	}
	return id, s.Store.SetStripeCustomer(ctx, orgID, id)
}

// Portal returns a link to the Stripe customer portal.
func (s *Service) Portal(ctx context.Context, orgID int64, returnURL string) (string, error) {
	if !s.Enabled() {
		return "", ErrDisabled
	}
	b, err := s.Store.GetBilling(ctx, orgID)
	if err != nil {
		return "", err
	}
	if b.Customer == "" {
		return "", errors.New("no billing account yet: choose a paid plan first")
	}
	return s.Client.CreatePortal(ctx, b.Customer, returnURL)
}

// ---- Webhooks ----

type event struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Data struct {
		Object json.RawMessage `json:"object"`
	} `json:"data"`
}

type stripeObject struct {
	ID                string            `json:"id"`
	Customer          string            `json:"customer"`
	Subscription      string            `json:"subscription"`
	Status            string            `json:"status"`
	ClientReferenceID string            `json:"client_reference_id"`
	Metadata          map[string]string `json:"metadata"`
	CurrentPeriodEnd  int64             `json:"current_period_end"` // subscriptions
	Items             struct {
		Data []struct {
			Quantity int `json:"quantity"`
		} `json:"data"`
	} `json:"items"`
}

// HandleWebhook verifies and applies one Stripe event. Unknown event
// types are accepted and ignored.
func (s *Service) HandleWebhook(ctx context.Context, payload []byte, signature string) error {
	if !s.Enabled() {
		return ErrDisabled
	}
	if err := VerifySignature(payload, signature, s.WebhookSecret, s.now()); err != nil {
		return err
	}
	var ev event
	if err := json.Unmarshal(payload, &ev); err != nil || ev.ID == "" {
		return fmt.Errorf("bad event: %v", err)
	}
	first, err := s.Store.FirstBillingEvent(ctx, ev.ID)
	if err != nil || !first {
		return err // already handled: nothing to do
	}
	var obj stripeObject
	json.Unmarshal(ev.Data.Object, &obj)
	if err := s.apply(ctx, ev.Type, obj); err != nil {
		return fmt.Errorf("%s: %w", ev.Type, err)
	}
	if s.Changed != nil {
		s.Changed(ctx)
	}
	return nil
}

func (s *Service) apply(ctx context.Context, typ string, o stripeObject) error {
	// Licence subscriptions first: their events must not change the plan.
	if handled, err := s.applyLicense(ctx, typ, o); handled {
		return err
	}
	switch typ {
	case "checkout.session.completed":
		org := metaID(o.Metadata, "org_id")
		if org == 0 {
			org, _ = strconv.ParseInt(o.ClientReferenceID, 10, 64)
		}
		if org == 0 || o.Subscription == "" {
			return nil
		}
		if o.Customer != "" {
			if err := s.Store.SetStripeCustomer(ctx, org, o.Customer); err != nil {
				return err
			}
		}
		s.Log.Info("subscription started", "org_id", org, "plan_id", metaID(o.Metadata, "plan_id"))
		if err := s.Store.SetSubscription(ctx, org, o.Subscription, sqlstore.BillingActive, metaID(o.Metadata, "plan_id")); err != nil {
			return err
		}
		return s.resumeIfBilling(ctx, org)
	case "customer.subscription.updated":
		org, err := s.orgOf(ctx, o)
		if err != nil {
			return err
		}
		switch o.Status {
		case "active", "trialing":
			if err := s.Store.SetSubscription(ctx, org, o.ID, sqlstore.BillingActive, metaID(o.Metadata, "plan_id")); err != nil {
				return err
			}
			return s.resumeIfBilling(ctx, org)
		case "past_due", "unpaid":
			return s.Store.MarkPastDue(ctx, org, s.now())
		case "canceled", "incomplete_expired":
			return s.Store.EndSubscription(ctx, org, 0)
		}
		return nil
	case "customer.subscription.deleted":
		org, err := s.orgOf(ctx, o)
		if err != nil {
			return err
		}
		s.Log.Info("subscription ended", "org_id", org)
		return s.Store.EndSubscription(ctx, org, 0) // back to the default (free) plan
	case "invoice.payment_failed":
		org, err := s.Store.OrgByStripeCustomer(ctx, o.Customer)
		if err != nil {
			return ignoreNotFound(err)
		}
		s.Log.Warn("payment failed", "org_id", org)
		return s.Store.MarkPastDue(ctx, org, s.now())
	case "invoice.paid":
		org, err := s.Store.OrgByStripeCustomer(ctx, o.Customer)
		if err != nil {
			return ignoreNotFound(err)
		}
		b, err := s.Store.GetBilling(ctx, org)
		if err != nil || b.Subscription == "" {
			return err
		}
		if err := s.Store.SetSubscription(ctx, org, b.Subscription, sqlstore.BillingActive, 0); err != nil {
			return err
		}
		return s.resumeIfBilling(ctx, org)
	}
	return nil
}

// orgOf finds the org of a subscription object (metadata, else customer).
func (s *Service) orgOf(ctx context.Context, o stripeObject) (int64, error) {
	if id := metaID(o.Metadata, "org_id"); id != 0 {
		return id, nil
	}
	return s.Store.OrgByStripeCustomer(ctx, o.Customer)
}

func metaID(m map[string]string, key string) int64 {
	id, _ := strconv.ParseInt(m[key], 10, 64)
	return id
}

func ignoreNotFound(err error) error {
	if errors.Is(err, sqlstore.ErrNotFound) {
		return nil // a customer this server doesn't know (another app on the account)
	}
	return err
}

// resumeIfBilling lifts a suspension that billing made.
func (s *Service) resumeIfBilling(ctx context.Context, orgID int64) error {
	o, err := s.Store.GetOrg(ctx, orgID)
	if err != nil {
		return err
	}
	if !o.SuspendedAt.IsZero() && o.Suspended == SuspendReason {
		s.Log.Info("payment received: organisation resumed", "org_id", orgID)
		return s.Store.SuspendOrg(ctx, orgID, false, "")
	}
	return nil
}

// ---- Daily jobs ----

// ReportUsage sends one UTC day's usage of every subscribed org to the
// Stripe meters (once per org and day).
func (s *Service) ReportUsage(ctx context.Context, day time.Time) error {
	if !s.Enabled() {
		return nil
	}
	orgs, err := s.Store.SubscribedOrgs(ctx)
	if err != nil || len(orgs) == 0 {
		return err // nobody to bill: don't touch Stripe at all
	}
	m, err := s.meters(ctx)
	if err != nil {
		return err
	}
	dayNum := sqlstore.DayNumber(day)
	end := time.Date(day.Year(), day.Month(), day.Day(), 23, 59, 59, 0, time.UTC)
	if end.After(s.now()) {
		end = s.now()
	}
	var errs []error
	for _, org := range orgs {
		done, err := s.Store.BillingReported(ctx, org, dayNum)
		if err != nil || done {
			continue
		}
		if err := s.reportOrg(ctx, m, org, dayNum, end); err != nil {
			errs = append(errs, fmt.Errorf("org %d: %w", org, err))
			continue
		}
		s.Store.MarkBillingReported(ctx, org, dayNum)
	}
	return errors.Join(errs...)
}

func (s *Service) reportOrg(ctx context.Context, m meterSet, org int64, day int, at time.Time) error {
	b, err := s.Store.GetBilling(ctx, org)
	if err != nil || b.Customer == "" {
		return err
	}
	rows, err := s.Store.OrgUsage(ctx, org, day, day)
	if err != nil {
		return err
	}
	var u sqlstore.Usage
	if len(rows) > 0 {
		u = rows[0]
	}
	hosts, err := s.Store.HostsSeenSince(ctx, org, at.Add(-24*time.Hour))
	if err != nil {
		return err
	}
	values := []struct {
		m     meter
		value int64
	}{
		{m.Hosts, int64(hosts)},
		{m.LogMiB, ceilDiv(u.LogBytes, mib)},
		{m.SpansK, ceilDiv(u.Spans, spansPerUnit)},
	}
	for _, v := range values {
		id := fmt.Sprintf("ulm-%d-%d-%s", org, day, v.m.Event)
		if err := s.Client.MeterEvent(ctx, v.m.Event, b.Customer, v.value, id, at); err != nil {
			return err
		}
	}
	return nil
}

func ceilDiv(a, b int64) int64 {
	if a <= 0 {
		return 0
	}
	return (a + b - 1) / b
}

// EnforceGrace suspends orgs that stayed past due longer than GracePeriod.
func (s *Service) EnforceGrace(ctx context.Context) error {
	orgs, err := s.Store.PastDueBefore(ctx, s.now().Add(-GracePeriod))
	if err != nil {
		return err
	}
	for _, org := range orgs {
		s.Log.Warn("payment overdue for 7 days: organisation suspended", "org_id", org)
		if err := s.Store.SuspendOrg(ctx, org, true, SuspendReason); err != nil {
			return err
		}
	}
	if len(orgs) > 0 && s.Changed != nil {
		s.Changed(ctx)
	}
	return nil
}

// Run reports usage and enforces the grace period every hour (yesterday's
// usage goes out once the day is over; missed days are caught up for 3
// days) until ctx ends.
func (s *Service) Run(ctx context.Context) {
	if !s.Enabled() {
		return
	}
	tick := func() {
		now := s.now().UTC()
		for back := 3; back >= 1; back-- {
			if err := s.ReportUsage(ctx, now.AddDate(0, 0, -back)); err != nil {
				s.Log.Warn("report usage to stripe", "err", err)
			}
		}
		if err := s.EnforceGrace(ctx); err != nil {
			s.Log.Warn("billing grace period", "err", err)
		}
	}
	tick()
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}

// Describe is a short status line for logs ("test mode" for test keys).
func (s *Service) Describe() string {
	if !s.Enabled() {
		return "off"
	}
	if strings.HasPrefix(s.Client.Key, "sk_test_") || strings.HasPrefix(s.Client.Key, "rk_test_") {
		return "stripe (test mode)"
	}
	return "stripe (live)"
}

// quantity is a subscription's quantity (its first item), or 0.
func (o stripeObject) quantity() int {
	if len(o.Items.Data) > 0 {
		return o.Items.Data[0].Quantity
	}
	return 0
}
