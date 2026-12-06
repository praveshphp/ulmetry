package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/praveshphp/ulmetry/internal/license"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/version"
)

// setupLicensing returns the licence guard (self-hosted servers) or the
// licence issuer (SaaS, i.e. app.aivapour.com).
//
// SaaS mode needs the licence signing key. That is what keeps a
// self-hosted copy from switching to -saas to escape its licence: only
// app.aivapour.com has the key. Development builds (no release key built
// in) fall back to the public development key, so local SaaS testing
// needs no setup.
func setupLicensing(ctx context.Context, cfg Config, store *sqlstore.Store, log *slog.Logger) (*license.Guard, *license.Issuer, error) {
	var issuer *license.Issuer
	seed := cfg.LicenseSigningKey
	if seed == "" && cfg.SaaS && !license.IsRelease() {
		seed = license.DevSigningKey()
		log.Warn("development build: signing licence keys with the development key")
	}
	if seed != "" {
		priv, err := license.ParseSeed(seed)
		if err != nil {
			return nil, nil, fmt.Errorf("ULM_LICENSE_SIGNING_KEY: %w", err)
		}
		if !license.Matches(priv) {
			return nil, nil, errors.New("ULM_LICENSE_SIGNING_KEY does not match the licence public key built into this binary")
		}
		issuer = &license.Issuer{Store: store, Priv: priv, Log: log}
	}
	if cfg.SaaS {
		if issuer == nil {
			return nil, nil, errors.New("SaaS mode needs ULM_LICENSE_SIGNING_KEY (the licence signing key; see `ulm-server license keygen`)")
		}
		return nil, issuer, nil
	}
	guard := &license.Guard{Store: store, Pub: license.PublicKey(), ServerURL: cfg.LicenseServer,
		Version: version.Version, Log: log}
	if err := guard.Load(ctx); err != nil {
		return nil, nil, fmt.Errorf("load licence: %w", err)
	}
	st := guard.Status(ctx)
	log.Info("licence", "state", st.State, "hosts_allowed", st.HostsAllow, "hosts", st.HostsUsed, "install", st.InstallID)
	return guard, issuer, nil
}

// selfHostOffer gives the website the self-hosted prices, when this server
// sells licences.
func selfHostOffer(issuer *license.Issuer) func(context.Context) (license.Offer, error) {
	if !issuer.Enabled() {
		return nil
	}
	return issuer.Offer
}
