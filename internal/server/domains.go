package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/scrub"
	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
)

// applyDomainDefaults fills settings implied by SaaS mode and the
// app./ingest. domains.
func applyDomainDefaults(cfg *Config) {
	if cfg.SaaS {
		// Customers must not be able to probe the server's private network.
		cfg.BlockPrivateTargets = true
		if cfg.Signup == "" {
			cfg.Signup = "open"
		}
	}
	if cfg.Site == "" {
		cfg.Site = "off"
		if cfg.SaaS {
			cfg.Site = "on" // the public pages: home, pricing, product pages
		}
	}
	if cfg.Signup == "" {
		cfg.Signup = "off"
	}
	if cfg.AppDomain != "" && cfg.PublicURL == "" {
		cfg.PublicURL = "https://" + cfg.AppDomain
	}
	// Both names get Let's Encrypt certificates unless TLS is set up
	// explicitly.
	if (cfg.AppDomain != "" || cfg.IngestDomain != "") && !cfg.TLS.Enabled() {
		for _, d := range []string{cfg.AppDomain, cfg.IngestDomain, cfg.StatusDomain} {
			if d != "" {
				cfg.TLS.Domains = append(cfg.TLS.Domains, d)
			}
		}
	}
}

// ingestURL is the address agents should send to (the installer bakes it
// into agent.yaml).
func ingestURL(cfg Config) string {
	if cfg.IngestDomain != "" {
		return "https://" + cfg.IngestDomain
	}
	return cfg.PublicURL
}

// isIngestPath: what agents and apps use (plus health checks, which a load
// balancer may call on either name).
func isIngestPath(p string) bool {
	return strings.HasPrefix(p, "/ingest/") || p == "/v1/traces" || p == "/v1/logs" || p == "/install.sh" ||
		strings.HasPrefix(p, "/download/") || p == "/api/v1/health"
}

// splitDomains serves only the dashboard on the app domain and only data
// intake on the ingest domain. Requests to any other name (the IP address,
// localhost) get everything, so a misconfigured DNS record can't lock the
// operator out. (gRPC is routed before this, so OTLP over gRPC works on
// every name.)
func splitDomains(cfg Config, next http.Handler) http.Handler {
	if cfg.AppDomain == "" && cfg.IngestDomain == "" {
		return next
	}
	app, ingest := strings.ToLower(cfg.AppDomain), strings.ToLower(cfg.IngestDomain)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		switch {
		case host == ingest && ingest != "" && !isIngestPath(r.URL.Path):
			if r.URL.Path == "/" && cfg.PublicURL != "" {
				http.Redirect(w, r, cfg.PublicURL, http.StatusFound)
				return
			}
			http.Error(w, "This address only receives monitoring data. The dashboard is at "+cfg.PublicURL, http.StatusNotFound)
			return
		case host == app && app != "" && ingest != "" && (strings.HasPrefix(r.URL.Path, "/ingest/") || r.URL.Path == "/v1/traces" || r.URL.Path == "/v1/logs"):
			http.Error(w, "Send monitoring data to https://"+ingest, http.StatusNotFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// deleteOrgData closes an org's open stores and removes its data folder
// (after its rows were deleted from SQLite).
func deleteOrgData(dataDir string, orgID int64, m *metricstore.Manager, l *logstore.Manager, t *tracestore.Manager) error {
	var errs []error
	// A TSDB may be in use by an in-flight request for a few milliseconds.
	var err error
	for i := 0; i < 20; i++ {
		if err = m.DropOrg(orgID); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	errs = append(errs, err, l.DropOrg(orgID), t.DropOrg(orgID))
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(dataDir, "orgs", strconv.FormatInt(orgID, 10)))
}

// ingestDomainURL is the ingest address shown on the Setup page, or ""
// when data goes to the dashboard's own address.
func ingestDomainURL(cfg Config) string {
	if cfg.IngestDomain != "" {
		return "https://" + cfg.IngestDomain
	}
	return ""
}

// serverNames are this server's own names (never accepted as a customer's
// status domain).
func serverNames(cfg Config) []string {
	names := append([]string{}, cfg.TLS.Domains...)
	for _, d := range []string{cfg.AppDomain, cfg.IngestDomain, cfg.StatusDomain} {
		if d != "" {
			names = append(names, d)
		}
	}
	return names
}

// seedSaaSPlans creates the beta's Free (default) and Paid plans the first
// time a SaaS server starts without plans. Every value is editable under
// Admin → Plans; self-hosted servers get no plans (no limits).
func seedSaaSPlans(ctx context.Context, cfg Config, store *sqlstore.Store) error {
	if !cfg.SaaS {
		return nil
	}
	// New orgs scrub emails and tokens from their logs unless the
	// super-admin chose otherwise ("0" = nothing).
	if v, err := store.Setting(ctx, sqlstore.SettingDefaultScrub); err != nil {
		return err
	} else if v == "" {
		if err := store.SetSetting(ctx, sqlstore.SettingDefaultScrub, strconv.Itoa(scrub.SaaSDefault)); err != nil {
			return err
		}
	}
	plans, err := store.ListPlans(ctx)
	if err != nil || len(plans) > 0 {
		return err
	}
	free := sqlstore.Plan{Name: "Free", Default: true, MaxHosts: 1, SamplesPerSec: 100,
		LogBytesPerDay: 100_000_000, SpansPerDay: 100_000, MaxChecks: 5, MinCheckSeconds: 60,
		MetricDays: 7, LogDays: 1, TraceDays: 1}
	paid := sqlstore.Plan{Name: "Paid", Currency: "usd",
		PriceMonthly: 1900, PricePerHost: 500, IncludedHosts: 3,
		PricePerLogGB: 50, IncludedLogGB: 10, PricePerMillionSpans: 20, IncludedMillionSpans: 5}
	for _, p := range []sqlstore.Plan{free, paid} {
		if _, err := store.SavePlan(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// days converts a retention to whole days (for the pricing page).
func days(d time.Duration) int { return int(d / (24 * time.Hour)) }
