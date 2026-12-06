package license

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Free keys are valid for freeValid and renewed by the check-in once less
// than freeRenewBelow is left, so a server that checks in never sees a
// warning, and one that stops checking in stops after expiry + grace.
const (
	freeValid      = 35 * 24 * time.Hour
	freeRenewBelow = 21 * 24 * time.Hour
	// PaidMargin is added to a paid period's end, so a renewal webhook that
	// arrives a little late doesn't make the key expire.
	PaidMargin = 3 * 24 * time.Hour
)

// SettingSelfHost is the settings key of the self-hosted offer.
const SettingSelfHost = "selfhost"

// Offer is how self-hosted licences are sold (Admin → Self-hosted).
type Offer struct {
	FreeEnabled  bool   `json:"free_enabled"`  // free keys can be had (and free keys renew)
	FreeHosts    int    `json:"free_hosts"`    // hosts in a free key, and free in a paid one
	PriceMonthly int64  `json:"price_monthly"` // per paid host per month, in cents (0 = not offered)
	PriceYearly  int64  `json:"price_yearly"`  // per paid host per year, in cents (0 = not offered)
	Currency     string `json:"currency"`      // ISO code, lower case
}

// DefaultOffer: free keys for 1 host on, no paid prices yet.
func DefaultOffer() Offer { return Offer{FreeEnabled: true, FreeHosts: 1, Currency: "usd"} }

// Validate checks an offer before it is saved.
func (o *Offer) Validate() error {
	o.Currency = strings.ToLower(strings.TrimSpace(o.Currency))
	switch {
	case o.FreeHosts < 0 || o.FreeHosts > 1000:
		return errors.New("free hosts must be 0–1000")
	case o.PriceMonthly < 0 || o.PriceYearly < 0 || o.PriceMonthly > 1_000_000 || o.PriceYearly > 10_000_000:
		return errors.New("prices must be between 0 and 10,000 per host")
	case len(o.Currency) != 3:
		return errors.New("currency must be a 3-letter code such as usd")
	}
	return nil
}

// Issuer runs the licence side of app.aivapour.com: free keys, renewals
// through the check-in, and keys signed from licence rows.
type Issuer struct {
	Store *sqlstore.Store
	Priv  ed25519.PrivateKey
	Log   *slog.Logger
	Now   func() time.Time
}

func (i *Issuer) now() time.Time {
	if i.Now != nil {
		return i.Now()
	}
	return time.Now()
}

// Enabled reports whether this server can sign keys.
func (i *Issuer) Enabled() bool { return i != nil && i.Priv != nil }

// ErrNoSigningKey: the server has no ULM_LICENSE_SIGNING_KEY.
var ErrNoSigningKey = errors.New("this server cannot issue licence keys (ULM_LICENSE_SIGNING_KEY is not set)")

// Key signs the key for a licence row. The same row always gives the same
// key; any change to it (UpdateLicense moves updated_at) gives a new one.
func (i *Issuer) Key(l sqlstore.License) (string, error) {
	if !i.Enabled() {
		return "", ErrNoSigningKey
	}
	return Sign(Payload{ID: l.ID, Customer: l.Customer, Email: l.Email, Hosts: l.Hosts, Kind: l.Kind,
		IssuedAt: l.UpdatedAt.Unix(), Expires: l.ExpiresAt.Unix()}, i.Priv)
}

// Offer returns the self-hosted offer.
func (i *Issuer) Offer(ctx context.Context) (Offer, error) {
	o := DefaultOffer()
	raw, err := i.Store.Setting(ctx, SettingSelfHost)
	if err != nil || raw == "" {
		return o, err
	}
	err = json.Unmarshal([]byte(raw), &o)
	return o, err
}

// SaveOffer stores the offer.
func (i *Issuer) SaveOffer(ctx context.Context, o Offer) error {
	if err := o.Validate(); err != nil {
		return err
	}
	raw, _ := json.Marshal(o)
	return i.Store.SetSetting(ctx, SettingSelfHost, string(raw))
}

// FreeLicense returns the org's licence, creating a free one if it has
// none. It fails when free keys are switched off and the org has nothing.
func (i *Issuer) FreeLicense(ctx context.Context, org sqlstore.Org, email string) (sqlstore.License, error) {
	l, err := i.Store.OrgLicense(ctx, org.ID)
	if err == nil {
		return i.renewFree(ctx, l)
	}
	if !errors.Is(err, sqlstore.ErrNotFound) {
		return l, err
	}
	offer, err := i.Offer(ctx)
	if err != nil {
		return l, err
	}
	if !offer.FreeEnabled || offer.FreeHosts == 0 {
		return l, errors.New("free self-hosted keys are not offered at the moment: buy hosts instead")
	}
	return i.Store.CreateLicense(ctx, sqlstore.License{OrgID: org.ID, Customer: org.Name, Email: email,
		Kind: KindFree, Hosts: offer.FreeHosts, FreeHosts: offer.FreeHosts, ExpiresAt: i.now().Add(freeValid)})
}

// renewFree extends an active free licence while free keys are offered,
// keeping its host count in line with the offer.
func (i *Issuer) renewFree(ctx context.Context, l sqlstore.License) (sqlstore.License, error) {
	if l.Kind != KindFree || l.Status != sqlstore.LicenseActive {
		return l, nil
	}
	offer, err := i.Offer(ctx)
	if err != nil || !offer.FreeEnabled || offer.FreeHosts == 0 {
		return l, err
	}
	now := i.now()
	if l.ExpiresAt.Sub(now) >= freeRenewBelow && l.Hosts == offer.FreeHosts {
		return l, nil
	}
	l.ExpiresAt, l.Hosts, l.FreeHosts = now.Add(freeValid), offer.FreeHosts, offer.FreeHosts
	return i.Store.UpdateLicense(ctx, l)
}

// Checkin handles a self-hosted server's daily report.
func (i *Issuer) Checkin(ctx context.Context, req CheckinRequest) (CheckinResponse, error) {
	req.InstallID = strings.TrimSpace(req.InstallID)
	if !validInstallID(req.InstallID) {
		return CheckinResponse{}, errors.New("bad install_id")
	}
	in := sqlstore.Install{InstallID: req.InstallID, Version: clip(req.Version, 40), OS: clip(req.OS, 40),
		Hosts: max(req.Hosts, 0), Orgs: max(req.Orgs, 0), LastSeen: i.now()}
	if req.Key == "" {
		return CheckinResponse{Status: "trial"}, i.Store.RecordInstall(ctx, in)
	}
	p, err := Parse(req.Key, i.Priv.Public().(ed25519.PublicKey))
	if err != nil {
		return CheckinResponse{Status: "invalid", Message: "This licence key is not valid."}, i.Store.RecordInstall(ctx, in)
	}
	in.LicenseID = p.ID
	if err := i.Store.RecordInstall(ctx, in); err != nil {
		return CheckinResponse{}, err
	}
	l, err := i.Store.GetLicense(ctx, p.ID)
	if errors.Is(err, sqlstore.ErrNotFound) {
		return CheckinResponse{Status: "unknown", Message: "This licence is not known to the licence server."}, nil
	}
	if err != nil {
		return CheckinResponse{}, err
	}
	if l.Status == sqlstore.LicenseRevoked {
		msg := "This licence key was withdrawn."
		if l.Note != "" {
			msg += " " + l.Note
		}
		return CheckinResponse{Status: "revoked", Message: msg}, nil
	}
	if l.Kind == KindFree && l.OrgID > 0 {
		if _, err := i.Store.GetOrg(ctx, l.OrgID); err == nil { // the account still exists
			if l, err = i.renewFree(ctx, l); err != nil {
				return CheckinResponse{}, err
			}
		}
	}
	resp := CheckinResponse{Status: "ok", Message: i.message(ctx, l)}
	key, err := i.Key(l)
	if err != nil {
		return CheckinResponse{}, err
	}
	if key != strings.TrimSpace(req.Key) {
		resp.Key = key
	}
	return resp, nil
}

// message is a line for Admin → Licence about what happens next.
func (i *Issuer) message(ctx context.Context, l sqlstore.License) string {
	switch {
	case l.Status == sqlstore.LicenseCanceled:
		return fmt.Sprintf("The subscription has ended: this key is valid until %s.", l.ExpiresAt.Format("2 Jan 2006"))
	case l.Kind == KindFree:
		if o, err := i.Offer(ctx); err == nil && !o.FreeEnabled {
			return fmt.Sprintf("Free keys are no longer renewed: this key is valid until %s. Buy hosts to keep monitoring.", l.ExpiresAt.Format("2 Jan 2006"))
		}
	}
	return ""
}

// validInstallID: "inst_" and 32 hex digits, as Guard makes them.
func validInstallID(s string) bool {
	if len(s) != 37 || !strings.HasPrefix(s, "inst_") {
		return false
	}
	for _, c := range s[5:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}
