package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/praveshphp/ulmetry/internal/license"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Self-hosted licences are sold as a Stripe subscription with a quantity:
// the number of paid hosts, at a price per host per month or per year.
// The subscription is separate from the org's hosted plan, and its events
// carry metadata kind=license so they never change the plan.

const selfHostStripeSetting = "selfhost_stripe"

// selfHostPrices is what Ulmetry made in Stripe for licences.
type selfHostPrices struct {
	Product string     `json:"product,omitempty"`
	Month   *priceInfo `json:"month,omitempty"`
	Year    *priceInfo `json:"year,omitempty"`
}

// LicenseCheckout returns a Stripe Checkout URL for a licence covering
// hosts hosts (the free ones included) billed every interval ("month" or
// "year").
func (s *Service) LicenseCheckout(ctx context.Context, org sqlstore.Org, email string, hosts int, interval, successURL, cancelURL string) (string, error) {
	if !s.Enabled() {
		return "", ErrDisabled
	}
	if s.Issuer == nil {
		return "", license.ErrNoSigningKey
	}
	offer, err := s.Issuer.Offer(ctx)
	if err != nil {
		return "", err
	}
	amount := offer.PriceMonthly
	if interval == "year" {
		amount = offer.PriceYearly
	} else if interval != "month" {
		return "", errors.New(`interval must be "month" or "year"`)
	}
	if amount <= 0 {
		return "", fmt.Errorf("self-hosted licences are not sold per %s at the moment", interval)
	}
	free := 0
	if offer.FreeEnabled {
		free = offer.FreeHosts
	}
	paid := hosts - free
	if paid < 1 || hosts > 10000 {
		return "", fmt.Errorf("choose more than %d host(s) (the first %d are free) and at most 10,000", free, free)
	}
	if l, err := s.Store.OrgLicense(ctx, org.ID); err == nil && l.StripeSubscription != "" && l.Status == sqlstore.LicenseActive {
		return "", errors.New("this organisation already pays for a licence: change it under Manage billing")
	}
	price, err := s.selfHostPrice(ctx, interval, amount, offer.Currency)
	if err != nil {
		return "", err
	}
	customer, err := s.customer(ctx, org.ID, email)
	if err != nil {
		return "", err
	}
	meta := map[string]string{"kind": "license", "org_id": strconv.FormatInt(org.ID, 10),
		"hosts": strconv.Itoa(hosts), "free_hosts": strconv.Itoa(free), "interval": interval}
	return s.Client.CreateQuantityCheckout(ctx, customer, price, paid, meta, successURL, cancelURL)
}

// selfHostPrice returns the Stripe price for interval, making the product
// and a new price when the amount or currency changed.
func (s *Service) selfHostPrice(ctx context.Context, interval string, amount int64, currency string) (string, error) {
	var sp selfHostPrices
	if raw, err := s.Store.Setting(ctx, selfHostStripeSetting); err != nil {
		return "", err
	} else if raw != "" {
		json.Unmarshal([]byte(raw), &sp)
	}
	cur := &sp.Month
	if interval == "year" {
		cur = &sp.Year
	}
	if (*cur).same(currency, amount, 0) {
		return (*cur).ID, nil
	}
	var err error
	if sp.Product == "" {
		if sp.Product, err = s.Client.CreateNamedProduct(ctx, "Ulmetry self-hosted licence (per host)"); err != nil {
			return "", err
		}
	}
	id, err := s.Client.CreatePrice(ctx, url.Values{"product": {sp.Product}, "currency": {currency},
		"unit_amount": {strconv.FormatInt(amount, 10)}, "recurring[interval]": {interval}})
	if err != nil {
		return "", err
	}
	old := *cur
	*cur = &priceInfo{ID: id, Currency: currency, Amount: amount}
	raw, _ := json.Marshal(sp)
	if err := s.Store.SetSetting(ctx, selfHostStripeSetting, string(raw)); err != nil {
		return "", err
	}
	if old != nil {
		if err := s.Client.ArchivePrice(ctx, old.ID); err != nil {
			s.Log.Warn("archive old licence price", "price", old.ID, "err", err)
		}
	}
	return id, nil
}

// applyLicense handles the Stripe events of licence subscriptions. It
// reports whether the event was one (and so must not touch the org's plan).
func (s *Service) applyLicense(ctx context.Context, typ string, o stripeObject) (bool, error) {
	switch typ {
	case "checkout.session.completed":
		if o.Metadata["kind"] != "license" {
			return false, nil
		}
		return true, s.licenseStarted(ctx, o)
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
		l, err := s.Store.LicenseBySubscription(ctx, o.ID)
		if errors.Is(err, sqlstore.ErrNotFound) {
			// A licence subscription seen before its checkout completed:
			// the checkout event sets it up.
			return o.Metadata["kind"] == "license", nil
		}
		if err != nil {
			return true, err
		}
		if typ == "customer.subscription.deleted" {
			return true, s.licenseEnded(ctx, l)
		}
		return true, s.licenseUpdated(ctx, l, o)
	case "invoice.paid", "invoice.payment_failed":
		l, err := s.Store.LicenseBySubscription(ctx, o.Subscription)
		if errors.Is(err, sqlstore.ErrNotFound) {
			return false, nil
		}
		if err == nil && typ == "invoice.payment_failed" {
			// The key isn't extended until a payment succeeds; it keeps
			// working until it expires (plus the server's grace period).
			s.Log.Warn("licence payment failed", "license_id", l.ID, "org_id", l.OrgID)
		}
		return true, err
	}
	return false, nil
}

// licenseStarted turns the org's licence (or a new one) into a paid one.
func (s *Service) licenseStarted(ctx context.Context, o stripeObject) error {
	org := metaID(o.Metadata, "org_id")
	if org == 0 || o.Subscription == "" {
		return nil
	}
	hosts, _ := strconv.Atoi(o.Metadata["hosts"])
	free, _ := strconv.Atoi(o.Metadata["free_hosts"])
	kind, period := license.KindMonthly, 31*24*time.Hour
	if o.Metadata["interval"] == "year" {
		kind, period = license.KindYearly, 366*24*time.Hour
	}
	if o.Customer != "" {
		if err := s.Store.SetStripeCustomer(ctx, org, o.Customer); err != nil {
			return err
		}
	}
	expires := s.now().Add(period + license.PaidMargin) // until the subscription event gives the exact period end
	l, err := s.Store.OrgLicense(ctx, org)
	switch {
	case errors.Is(err, sqlstore.ErrNotFound):
		og, err := s.Store.GetOrg(ctx, org)
		if err != nil {
			return ignoreNotFound(err)
		}
		email := ""
		if owners, err := s.Store.OwnerEmails(ctx, org); err == nil && len(owners) > 0 {
			email = owners[0]
		}
		l, err = s.Store.CreateLicense(ctx, sqlstore.License{OrgID: org, Customer: og.Name, Email: email, Kind: kind,
			Hosts: hosts, FreeHosts: free, ExpiresAt: expires, StripeSubscription: o.Subscription})
		if err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		l.Kind, l.Hosts, l.FreeHosts, l.Status, l.StripeSubscription = kind, hosts, free, sqlstore.LicenseActive, o.Subscription
		if expires.After(l.ExpiresAt) {
			l.ExpiresAt = expires
		}
		if l, err = s.Store.UpdateLicense(ctx, l); err != nil {
			return err
		}
	}
	s.Log.Info("self-hosted licence bought", "license_id", l.ID, "org_id", org, "hosts", hosts, "kind", kind)
	return nil
}

// licenseUpdated follows the subscription: a new period extends the key,
// a changed quantity changes the host count.
func (s *Service) licenseUpdated(ctx context.Context, l sqlstore.License, o stripeObject) error {
	switch o.Status {
	case "active", "trialing":
		if o.CurrentPeriodEnd > 0 {
			l.ExpiresAt = time.Unix(o.CurrentPeriodEnd, 0).Add(license.PaidMargin)
		}
		if q := o.quantity(); q > 0 {
			l.Hosts = l.FreeHosts + q
		}
		l.Status = sqlstore.LicenseActive
		_, err := s.Store.UpdateLicense(ctx, l)
		return err
	case "canceled", "incomplete_expired":
		return s.licenseEnded(ctx, l)
	}
	return nil // past_due, unpaid: the key is not extended
}

// licenseEnded: the subscription is over. With free keys on, the licence
// becomes a free one again (its host count drops at the next check-in);
// otherwise it is marked canceled and works until it expires.
func (s *Service) licenseEnded(ctx context.Context, l sqlstore.License) error {
	offer, err := s.Issuer.Offer(ctx)
	if err != nil {
		return err
	}
	l.StripeSubscription = ""
	if offer.FreeEnabled && offer.FreeHosts > 0 && l.OrgID > 0 {
		l.Kind, l.Hosts, l.FreeHosts, l.Status = license.KindFree, offer.FreeHosts, offer.FreeHosts, sqlstore.LicenseActive
	} else {
		l.Status = sqlstore.LicenseCanceled
	}
	s.Log.Info("self-hosted licence subscription ended", "license_id", l.ID, "org_id", l.OrgID)
	_, err = s.Store.UpdateLicense(ctx, l)
	return err
}
