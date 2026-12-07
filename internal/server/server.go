// Package server wires ulm-server together: storage, ingest, API, the
// embedded dashboard and the background jobs, behind one HTTP server.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/praveshphp/ulmetry/internal/agentconf"
	"github.com/praveshphp/ulmetry/internal/agentdist"
	"github.com/praveshphp/ulmetry/internal/alert"
	"github.com/praveshphp/ulmetry/internal/api"
	"github.com/praveshphp/ulmetry/internal/auth"
	"github.com/praveshphp/ulmetry/internal/backup"
	"github.com/praveshphp/ulmetry/internal/billing"
	"github.com/praveshphp/ulmetry/internal/hosts"
	"github.com/praveshphp/ulmetry/internal/ingest"
	"github.com/praveshphp/ulmetry/internal/manual"
	"github.com/praveshphp/ulmetry/internal/otlp"
	"github.com/praveshphp/ulmetry/internal/query"
	"github.com/praveshphp/ulmetry/internal/quota"
	"github.com/praveshphp/ulmetry/internal/secrets"
	"github.com/praveshphp/ulmetry/internal/selfstats"
	"github.com/praveshphp/ulmetry/internal/site"
	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
	"github.com/praveshphp/ulmetry/internal/traces"
	"github.com/praveshphp/ulmetry/internal/uptime"
	"github.com/praveshphp/ulmetry/internal/version"
	"github.com/praveshphp/ulmetry/web"
	"github.com/praveshphp/ulmetry/wordpress"
)

// Config is the server configuration (from flags / env in cmd/ulm-server).
type Config struct {
	DataDir             string        // e.g. /var/lib/ulmetry
	Listen              string        // e.g. ":8080"
	Retention           time.Duration // raw metric retention
	Retention1m         time.Duration // 1-minute rollups (default 90 days)
	Retention1h         time.Duration // 1-hour rollups (default 1 year)
	LogRetention        time.Duration // log retention (default 7 days)
	SecureCookies       bool          // set when served over HTTPS
	PublicURL           string        // dashboard URL used in notification links
	SMTP                alert.SMTPConfig
	BlockPrivateTargets bool          // uptime checks may not target private addresses
	TraceRetention      time.Duration // default 3 days
	BackupDir           string        // "" = backups off
	BackupEvery         time.Duration // scheduled backup interval (0 = on request only)
	BackupKeep          int           // backups to keep
	TLS                 TLSOptions    // HTTPS (off when empty)
	TraceSampleRate     float64       // share of ordinary traces kept (default 0.1)
	OTLPGRPCListen      string        // e.g. ":4317" ("" = off; gRPC is also served on the main port)
	OTLPHTTPListen      string        // e.g. ":4318" ("" = off; /v1/traces is also on the main port)
	Signup              string        // "off", "invite" or "open" (see api.Signup*)
	SaaS                bool          // SaaS defaults: open sign-up, private check targets blocked, 30 s minimum check interval
	Site                string        // public pages (home, pricing, product pages): "on" or "off"; default on with SaaS
	AppDomain           string        // e.g. app.example.com: only the dashboard and API are served there
	IngestDomain        string        // e.g. ingest.example.com: only agents, OTLP and the installer
	TrustProxy          bool          // behind a reverse proxy: client IPs from X-Forwarded-For
	StatusDomain        string        // shared status page name, e.g. status.example.com (/<slug>; customer domains CNAME to it)
	StripeKey           string        // Stripe secret key ("" = billing off)
	StripeWebhookSecret string        // signing secret of the Stripe webhook endpoint
	StripeAPI           string        // Stripe API base URL (tests; default https://api.stripe.com)
	Region              string        // name of this server's own uptime probe region (default "main")
	LicenseServer       string        // self-hosted: licence check-in server (default https://app.aivapour.com)
	LicenseSigningKey   string        // base64 private key for signing licence keys (app.aivapour.com; required with SaaS)
	Log                 *slog.Logger
}

// ConfigDBPath is where the SQLite config database lives inside DataDir.
func ConfigDBPath(dataDir string) string { return filepath.Join(dataDir, "config.db") }

// Run starts the server and blocks until ctx is cancelled, then shuts down
// gracefully: stop accepting requests, finish in-flight ones, flush state,
// close storage.
func Run(ctx context.Context, cfg Config) error {
	log := cfg.Log
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return err
	}
	applyDomainDefaults(&cfg)
	store, err := sqlstore.Open(ctx, ConfigDBPath(cfg.DataDir))
	if err != nil {
		return fmt.Errorf("open config db: %w", err)
	}
	defer store.Close()
	if n, err := store.CountOrgs(ctx); err == nil && n == 0 {
		log.Warn("no organisation yet: run `ulm-server init` to create one and get an ingest key")
	}

	keys := auth.NewKeyCache(store, log)
	if err := keys.Reload(ctx); err != nil {
		return fmt.Errorf("load api keys: %w", err)
	}
	registry := hosts.NewRegistry(store, log)
	// Plan limits, checked on every ingest request.
	quotas := quota.New(store, log)
	if err := quotas.Load(ctx); err != nil {
		return fmt.Errorf("load quotas: %w", err)
	}
	// Metrics, logs and traces are kept as long as the server flags say,
	// capped per org by its plan (read from the quota service's copy).
	metrics := metricstore.New(cfg.DataDir, metricstore.Options{Retention: cfg.Retention, Retention1m: cfg.Retention1m,
		Retention1h: cfg.Retention1h, OrgRetention: quotas.MetricRetention}, log)
	defer metrics.Close()
	guard, issuer, err := setupLicensing(ctx, cfg, store, log)
	if err != nil {
		return err
	}
	registry.AllowNew = func(orgID int64, count func() int) error {
		if guard != nil { // self-hosted: the licence covers the whole server
			total, err := store.CountAllHosts(ctx)
			if err != nil {
				return err
			}
			if err := guard.AllowNewHost(total); err != nil {
				return err
			}
		}
		return quotas.AllowNewHost(orgID, count)
	}
	if guard != nil {
		registry.Allowed = guard.HostAllowed
	}
	engine := query.NewEngine(metrics, log)
	// The log manager seals and closes its stores when its Run job ends
	// (see the background jobs below).
	logs := logstore.NewManager(cfg.DataDir, logstore.Options{Retention: cfg.LogRetention}, log)
	logs.RetentionFor = quotas.LogRetention
	logs.BeforeAppend = scrubLogs(quotas.ScrubFlags) // the org's scrubbing choices, before anything is stored

	// Uptime checks and alerting.
	box, err := secrets.Load(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("load secret key: %w", err)
	}
	if err := store.SeedDefaultRules(ctx); err != nil {
		return fmt.Errorf("default alert rules: %w", err)
	}
	prober := uptime.NewProber(cfg.BlockPrivateTargets)
	checks := uptime.NewService(store, metrics, prober, log)
	checks.SetRegion(cfg.Region)
	dispatcher := alert.NewDispatcher(store, box, cfg.SMTP, log)
	counters := alert.NewLogCounters()
	logs.OnAppend = counters.Observe // count log-match rules at ingest
	alerts := alert.NewEngine(store, engine, registry, checks, counters, dispatcher, strings.TrimRight(cfg.PublicURL, "/"), log)

	// HTTPS: certificates, plus a plain-HTTP port for challenges and redirects.
	var tlsCfg *tls.Config
	var httpHandler http.Handler
	// Status pages on their own names (shared status domain, customer domains).
	statusHosts := newStatusHosts(store, cfg.StatusDomain, log)
	statusHosts.Reload(ctx)
	cfg.TLS.Allow = statusHosts.Allow

	if cfg.TLS.Enabled() {
		if tlsCfg, httpHandler, err = setupTLS(cfg.TLS, cfg.DataDir, cfg.Listen, log); err != nil {
			return err
		}
		cfg.SecureCookies = true // cookies only travel over HTTPS
	}

	// OpenTelemetry traces: receiver -> pipeline (request metrics + tail
	// sampling) -> trace store.
	traceStore := tracestore.NewManager(cfg.DataDir, tracestore.Options{Retention: cfg.TraceRetention}, log)
	traceStore.RetentionFor = quotas.TraceRetention
	traceStore.BeforeAppend = scrubSpans(quotas.ScrubFlags)
	pipeline := traces.New(traceStore, metrics, traces.Options{SampleRate: cfg.TraceSampleRate}, log)
	receiver := otlp.NewReceiver(keys, pipeline, log).WithQuota(quotas).WithLogs(logs)
	grpcServer := receiver.GRPCServer()

	stats := &selfstats.Sampler{} // ingest rates for the Server page

	// Backups of the whole server (all orgs), scheduled and on request.
	backups := &backup.Service{
		Src: backup.Sources{DataDir: cfg.DataDir, SQL: store, Metrics: metrics, Logs: logs, Traces: traceStore},
		Dir: cfg.BackupDir, Every: cfg.BackupEvery, Keep: cfg.BackupKeep, Log: log,
	}

	mux := http.NewServeMux()
	agentConf := agentconf.New(store) // remote agent config, edited in the dashboard
	mux.Handle("POST /ingest/v1/metrics", ingest.NewMetricsHandler(keys, registry, metrics, log).WithConfig(agentConf).WithQuota(quotas))
	mux.Handle("GET /ingest/v1/config", ingest.NewConfigHandler(keys, store, agentConf))
	mux.Handle("POST /ingest/v1/logs", ingest.NewLogsHandler(keys, registry, logs, log).WithQuota(quotas))
	mux.Handle("POST /v1/traces", receiver) // OTLP/HTTP on the main port too
	mux.HandleFunc("POST /v1/logs", receiver.ServeLogs)

	// Account emails (verification, password reset, invites) go out over
	// the same SMTP settings as email alerts.
	var mail func(to, subject, body string) error
	if cfg.SMTP.Enabled() {
		mail = func(to, subject, body string) error { return cfg.SMTP.Send([]string{to}, subject, body) }
	}
	sessions := auth.NewSessionCache(store, time.Minute)
	// Billing: Stripe Checkout, the customer portal, daily usage, webhooks.
	billingSvc := &billing.Service{Store: store, WebhookSecret: cfg.StripeWebhookSecret, Log: log,
		Issuer:  issuer,
		Changed: func(ctx context.Context) { quotas.Reload(ctx); sessions.Clear() }}
	if cfg.StripeKey != "" {
		billingSvc.Client = billing.NewClient(cfg.StripeKey)
		if cfg.StripeAPI != "" {
			billingSvc.Client.BaseURL = cfg.StripeAPI
		}
	}
	log.Info("billing", "mode", billingSvc.Describe())
	if err := seedSaaSPlans(ctx, cfg, store); err != nil {
		return fmt.Errorf("seed plans: %w", err)
	}

	minCheck := 0
	if cfg.SaaS {
		minCheck = 30
	}
	api.New(api.Deps{
		Store: store, Sessions: sessions, Keys: keys, Hosts: registry, Query: engine, Logs: logs,
		Uptime: checks, Prober: prober, Alerts: alerts, Traces: traceStore, Backups: backups, Metrics: metrics, AgentConf: agentConf, Stats: stats, DataDir: cfg.DataDir, Started: time.Now(), Notify: dispatcher, Secrets: box, EmailOn: cfg.SMTP.Enabled(),
		Billing: billingSvc, StatusShared: cfg.StatusDomain, StatusTarget: cfg.StatusDomain, ServerNames: serverNames(cfg),
		StatusDomainsChanged: func() { statusHosts.Reload(context.Background()) },
		Quota:                quotas, Mail: mail, BlockPrivate: cfg.BlockPrivateTargets, Signup: cfg.Signup, PublicURL: cfg.PublicURL, IngestURL: ingestDomainURL(cfg), TrustProxy: cfg.TrustProxy, MinCheckSeconds: minCheck,
		DeleteOrgData: func(orgID int64) error {
			return deleteOrgData(cfg.DataDir, orgID, metrics, logs, traceStore)
		},
		Guard: guard, Issuer: issuer,
		Log: log, SecureCookies: cfg.SecureCookies,
	}).Register(mux)
	agentdist.New(ingestURL(cfg), version.Version).Register(mux) // /install.sh and agent downloads
	wordpress.Register(mux)                                      // /download/ulmetry-wordpress.zip
	// The illustrated manual at /docs: super-admins only until it is made
	// public under Admin → Launch.
	docs, err := manual.New(manual.Options{
		Public: func(ctx context.Context) bool {
			v, _ := store.Setting(ctx, api.SettingDocsPublic)
			return v == "1"
		},
		SuperAdmin: func(r *http.Request) bool {
			c, err := r.Cookie(api.SessionCookie)
			if err != nil || c.Value == "" {
				return false
			}
			s, err := sessions.Lookup(r.Context(), c.Value)
			return err == nil && s.SuperAdmin
		},
	})
	if err != nil {
		return err
	}
	docs.Register(mux)

	var dashboard http.Handler = web.Handler()
	if cfg.Site == "on" {
		// The public pages. A signed-out visitor at "/" gets the home page
		// instead of the sign-in form.
		pages, err := site.New(site.Options{
			Plans: store.ListPlans, SignupOpen: cfg.Signup == api.SignupOpen, PublicURL: cfg.PublicURL,
			IngestURL: ingestURL(cfg), SessionCookie: api.SessionCookie, Log: log,
			SelfHost: selfHostOffer(issuer),
			Content: func(ctx context.Context) (site.Content, error) {
				v, err := store.Setting(ctx, site.SettingKey) // Admin → Website
				return site.ParseContent(v), err
			},
			ValidSession: func(ctx context.Context, token string) bool {
				_, err := sessions.Lookup(ctx, token) // cached for a minute after a hit
				return err == nil
			},
			MetricDays: days(cfg.Retention1h), LogDays: days(cfg.LogRetention), TraceDays: days(cfg.TraceRetention),
		})
		if err != nil {
			return err
		}
		pages.Register(mux)
		dashboard = pages.Home(dashboard)
	}
	mux.Handle("/", dashboard)

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           withGRPC(grpcServer, securityHeaders(statusHosts.Wrap(splitDomains(cfg, mux)), tlsCfg != nil)),
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	// Browsers talk HTTP/1.1 (or HTTP/2 over TLS); agents use cleartext
	// HTTP/2 with prior knowledge (h2c) in dev. Enabling both on one port
	// lets Go tell them apart by the HTTP/2 connection preface.
	srv.Protocols = new(http.Protocols)
	srv.Protocols.SetHTTP1(true)
	srv.Protocols.SetHTTP2(true)
	srv.Protocols.SetUnencryptedHTTP2(true)

	// Background jobs share bgCtx; the WaitGroup lets shutdown wait until
	// each has done its final flush.
	bgCtx, stopBG := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	start := func(fn func(context.Context)) {
		wg.Add(1)
		go func() { // each job runs in its own goroutine
			defer wg.Done()
			fn(bgCtx)
		}()
	}
	start(keys.Run)
	start(func(ctx context.Context) { registry.RunFlusher(ctx, 10*time.Second) })
	start(metrics.RunIdleCloser)
	start(metrics.RunRollups) // 1-minute and 1-hour rollups, hourly
	start(logs.Run)
	start(checks.Run)
	start(dispatcher.Run)
	start(alerts.Run)
	start(traceStore.Run)
	start(backups.Run)
	start(quotas.Run)
	start(billingSvc.Run)
	if guard != nil {
		start(guard.Run) // licence limit refresh and daily check-in
	}
	start((&trialReminders{store: store, mail: mail, publicURL: cfg.PublicURL, log: log, now: time.Now}).Run)
	start((&onboarding{store: store, mail: mail, publicURL: cfg.PublicURL, log: log, now: time.Now}).Run)
	start(func(ctx context.Context) { stats.Run(ctx.Done(), time.Minute) })
	// The pipeline gets its own context: on shutdown it must hand its last
	// traces to the store before the store closes.
	pipeCtx, stopPipe := context.WithCancel(context.Background())
	pipeDone := make(chan struct{})
	go func() { defer close(pipeDone); pipeline.Run(pipeCtx) }()
	stopAll := func() {
		grpcServer.Stop()
		stopPipe()
		<-pipeDone
		stopBG()
		wg.Wait()
	}
	otlpServers, err := startOTLP(cfg, receiver, grpcServer, tlsCfg, log)
	if err != nil {
		stopAll()
		return err
	}
	defer func() {
		for _, s := range otlpServers {
			s.Close()
		}
	}()
	start(func(ctx context.Context) { cleanSessions(ctx, store, log) })

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		stopAll()
		return err
	}
	log.Info("ulm-server listening", "addr", ln.Addr().String(), "data", cfg.DataDir, "version", version.Version)

	// Serve blocks, so it runs in a goroutine; its result arrives on errc.
	errc := make(chan error, 1)
	go func() {
		if tlsCfg != nil {
			errc <- srv.ServeTLS(ln, "", "") // certificates come from TLSConfig
		} else {
			errc <- srv.Serve(ln)
		}
	}()
	if tlsCfg != nil && cfg.TLS.HTTPListen != "" {
		plain := &http.Server{Addr: cfg.TLS.HTTPListen, Handler: httpHandler, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := plain.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Warn("http (redirect) listener", "addr", cfg.TLS.HTTPListen, "err", err)
			}
		}()
		defer plain.Close()
		log.Info("http listener redirects to https", "addr", cfg.TLS.HTTPListen)
	}

	select {
	case err := <-errc:
		stopAll()
		return err
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Warn("http shutdown", "err", err)
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Warn("serve", "err", err)
	}
	stopAll() // pipeline hands over its last traces, then stores flush and close
	return nil
}

// securityHeaders adds conservative headers to every response.
func securityHeaders(next http.Handler, https bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		if https {
			h.Set("Strict-Transport-Security", "max-age=31536000") // browsers keep using HTTPS
		}
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func cleanSessions(ctx context.Context, store *sqlstore.Store, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := store.DeleteExpiredSessions(ctx); err != nil {
				log.Warn("clean sessions", "err", err)
			}
			if err := store.DeleteExpiredTokens(ctx); err != nil {
				log.Warn("clean tokens", "err", err)
			}
		}
	}
}

// withGRPC sends gRPC calls (HTTP/2 + application/grpc) to the gRPC server
// and everything else to next, so one port can serve both.
func withGRPC(g *grpc.Server, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if otlp.IsGRPC(r) {
			g.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// closer is a running listener we stop on shutdown.
type closer interface{ Close() error }

// startOTLP opens the dedicated OTLP ports (4317 gRPC, 4318 HTTP).
func startOTLP(cfg Config, r *otlp.Receiver, g *grpc.Server, tlsCfg *tls.Config, log *slog.Logger) ([]closer, error) {
	var out []closer
	if cfg.OTLPGRPCListen != "" {
		ln, err := net.Listen("tcp", cfg.OTLPGRPCListen)
		if err != nil {
			return nil, fmt.Errorf("otlp grpc listener: %w", err)
		}
		if tlsCfg != nil {
			// The TLS listener decrypts; gRPC then reads plain HTTP/2 frames.
			ln = tls.NewListener(ln, tlsCfg)
		}
		go g.Serve(ln) // stopped by grpcServer.Stop() on shutdown
		log.Info("otlp grpc listening", "addr", ln.Addr().String())
	}
	if cfg.OTLPHTTPListen != "" {
		ln, err := net.Listen("tcp", cfg.OTLPHTTPListen)
		if err != nil {
			return nil, fmt.Errorf("otlp http listener: %w", err)
		}
		mux := http.NewServeMux()
		mux.Handle("POST /v1/traces", r)
		mux.HandleFunc("POST /v1/logs", r.ServeLogs)
		hs := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second}
		hs.Protocols = new(http.Protocols)
		hs.Protocols.SetHTTP1(true)
		hs.Protocols.SetUnencryptedHTTP2(true)
		if tlsCfg != nil {
			hs.TLSConfig = tlsCfg
			hs.Protocols.SetHTTP2(true)
			go hs.ServeTLS(ln, "", "")
		} else {
			go hs.Serve(ln)
		}
		out = append(out, hs)
		log.Info("otlp http listening", "addr", ln.Addr().String())
	}
	return out, nil
}
