// Command ulm-server is the Ulmetry server: ingest, storage, API and
// dashboard in one binary.
//
//	ulm-server init  -data ./data -email you@example.com   # first run
//	ulm-server serve -data ./data -listen :8080
//	ulm-server key create -data ./data -org 1 -name web-servers
//	ulm-server key revoke -data ./data -org 1 -id 3
//	ulm-server user create -data ./data -org 1 -email a@b.c
//	ulm-server backup -data ./data -out ./backups           # server stopped
//	ulm-server restore -in backup.tar.zst -data ./data-new
//	ULM_PROBE_TOKEN=ulmp_… ulm-server probe -server https://app.example.com   # another region
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/praveshphp/ulmetry/internal/alert"
	"github.com/praveshphp/ulmetry/internal/server"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/uptime"
	"github.com/praveshphp/ulmetry/internal/version"
)

const usage = `Usage: ulm-server <command> [flags]

Commands:
  serve         run the server
  init          create the first organisation, owner user and ingest key
  key create    create an API key for an org
  key revoke    revoke an API key
  user create   add a user to an org (or an existing user; -super-admin to promote)
  backup        back up a stopped server's data folder (a running server: use -backup-dir)
  restore       restore a backup into a new data folder
  probe         run an uptime probe in another region for a main server
  license keygen  make the licence signing key pair (once, for app.aivapour.com)
  license create  sign a licence key offline (needs ULM_LICENSE_SIGNING_KEY)
  version       print the version

Run "ulm-server <command> -h" for a command's flags.
Some flags also read an env var; "-h" on a command shows which (e.g. -data → ULM_DATA).
Email alerts and account emails use ULM_SMTP_HOST, ULM_SMTP_PORT (587), ULM_SMTP_USER, ULM_SMTP_PASS, ULM_SMTP_FROM.
Channel secrets are encrypted with ULM_SECRET_KEY or <data>/secret.key (back it up).
Billing (paid plans through Stripe) uses ULM_STRIPE_SECRET_KEY and ULM_STRIPE_WEBHOOK_SECRET.
Licence keys are signed with ULM_LICENSE_SIGNING_KEY (app.aivapour.com only; required with -saas).
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "serve":
		err = cmdServe(args)
	case "init":
		err = cmdInit(args)
	case "key":
		err = subcommand(args, map[string]func([]string) error{"create": cmdKeyCreate, "revoke": cmdKeyRevoke})
	case "user":
		err = subcommand(args, map[string]func([]string) error{"create": cmdUserCreate})
	case "backup":
		err = cmdBackup(args)
	case "restore":
		err = cmdRestore(args)
	case "probe":
		err = cmdProbe(args)
	case "license":
		err = subcommand(args, map[string]func([]string) error{"keygen": cmdLicenseKeygen, "create": cmdLicenseCreate})
	case "version", "-version", "--version":
		fmt.Println("ulm-server", version.Version)
	case "-h", "--help", "help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func subcommand(args []string, cmds map[string]func([]string) error) error {
	if len(args) == 0 {
		return errors.New("missing subcommand (see ulm-server -h)")
	}
	fn, ok := cmds[args[0]]
	if !ok {
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
	return fn(args[1:])
}

// env returns the env var value or def.
func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func dataFlag(fs *flag.FlagSet) *string {
	return fs.String("data", env("ULM_DATA", "./data"), "data directory (env ULM_DATA)")
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	data := dataFlag(fs)
	listen := fs.String("listen", env("ULM_LISTEN", ":8080"), "listen address (env ULM_LISTEN)")
	retention := fs.Duration("retention", 15*24*time.Hour, "raw metric retention")
	retention1m := fs.Duration("retention-1m", 90*24*time.Hour, "1-minute metric rollup retention")
	retention1h := fs.Duration("retention-1h", 365*24*time.Hour, "1-hour metric rollup retention")
	logRetention := fs.Duration("log-retention", 7*24*time.Hour, "log retention")
	secure := fs.Bool("secure-cookies", os.Getenv("ULM_SECURE_COOKIES") == "1", "mark cookies Secure (set when served over HTTPS)")
	publicURL := fs.String("public-url", os.Getenv("ULM_PUBLIC_URL"), "dashboard URL for links in notifications, e.g. https://app.example.com (env ULM_PUBLIC_URL)")
	blockPrivate := fs.Bool("checks-block-private", os.Getenv("ULM_CHECKS_BLOCK_PRIVATE") == "1", "refuse uptime checks to private/loopback addresses (env ULM_CHECKS_BLOCK_PRIVATE=1)")
	traceRetention := fs.Duration("trace-retention", 72*time.Hour, "trace retention")
	sampleRate := fs.Float64("trace-sample-rate", 0.1, "share of ordinary traces kept (errors and slow traces are always kept)")
	otlpGRPC := fs.String("otlp-grpc", env("ULM_OTLP_GRPC", ":4317"), "OTLP gRPC listen address, empty to disable (env ULM_OTLP_GRPC)")
	otlpHTTP := fs.String("otlp-http", env("ULM_OTLP_HTTP", ":4318"), "OTLP HTTP listen address, empty to disable (env ULM_OTLP_HTTP)")
	backupDir := fs.String("backup-dir", os.Getenv("ULM_BACKUP_DIR"), "folder for backups; empty disables them (env ULM_BACKUP_DIR)")
	backupEvery := fs.Duration("backup-every", 24*time.Hour, "time between scheduled backups when -backup-dir is set (0 = only on request)")
	backupKeep := fs.Int("backup-keep", 7, "number of backups to keep")
	tlsDomains := fs.String("tls-domains", os.Getenv("ULM_TLS_DOMAINS"), "comma-separated names for automatic Let's Encrypt certificates, e.g. app.example.com,ingest.example.com (env ULM_TLS_DOMAINS)")
	tlsEmail := fs.String("tls-email", os.Getenv("ULM_TLS_EMAIL"), "contact email for Let's Encrypt (optional; env ULM_TLS_EMAIL)")
	tlsCert := fs.String("tls-cert", os.Getenv("ULM_TLS_CERT"), "certificate file (PEM) to serve HTTPS with your own certificate (env ULM_TLS_CERT)")
	tlsKey := fs.String("tls-key", os.Getenv("ULM_TLS_KEY"), "private key file (PEM) for -tls-cert (env ULM_TLS_KEY)")
	httpListen := fs.String("http-listen", ":80", "with TLS: plain-HTTP port for certificate challenges and redirects to HTTPS (empty = off)")
	signup := fs.String("signup", os.Getenv("ULM_SIGNUP"), "who can create accounts: off (admins and invites only), invite (same, said on the login page) or open (anyone); default off, open with -saas (env ULM_SIGNUP)")
	saas := fs.Bool("saas", os.Getenv("ULM_SAAS") == "1", "SaaS defaults: open sign-up, uptime checks may not target private addresses, 30 s minimum check interval (env ULM_SAAS=1)")
	appDomain := fs.String("app-domain", os.Getenv("ULM_APP_DOMAIN"), "dashboard name, e.g. app.example.com; only the dashboard is served there (env ULM_APP_DOMAIN)")
	ingestDomain := fs.String("ingest-domain", os.Getenv("ULM_INGEST_DOMAIN"), "data intake name, e.g. ingest.example.com; only agents, OTLP and the installer are served there (env ULM_INGEST_DOMAIN)")
	trustProxy := fs.Bool("trust-proxy", os.Getenv("ULM_TRUST_PROXY") == "1", "behind a reverse proxy: take client IPs (for login rate limits) from X-Forwarded-For (env ULM_TRUST_PROXY=1)")
	statusDomain := fs.String("status-domain", os.Getenv("ULM_STATUS_DOMAIN"), "shared name for public status pages, e.g. status.example.com (/<org>); customers point their own status domain here with a CNAME (env ULM_STATUS_DOMAIN)")
	sitePages := fs.String("site", os.Getenv("ULM_SITE"), "public pages at /, /pricing, /product/...: on or off; default on with -saas (env ULM_SITE)")
	licenseServer := fs.String("license-server", env("ULM_LICENSE_SERVER", ""), "self-hosted: where the daily licence check-in goes (default https://app.aivapour.com; env ULM_LICENSE_SERVER)")
	region := fs.String("region", env("ULM_REGION", "main"), "name of this server's own uptime probe region, shown next to other probes' regions (env ULM_REGION)")
	debug := fs.Bool("debug", false, "debug logging")
	fs.Parse(args)
	switch *sitePages {
	case "", "on", "off":
	default:
		return fmt.Errorf("-site must be on or off (got %q)", *sitePages)
	}
	switch *signup {
	case "", "off", "invite", "open":
	default:
		return fmt.Errorf("-signup must be off, invite or open (got %q)", *signup)
	}

	// Outgoing email for alert notifications: server settings, from env.
	smtpPort, _ := strconv.Atoi(env("ULM_SMTP_PORT", "587"))
	smtpCfg := alert.SMTPConfig{
		Host: os.Getenv("ULM_SMTP_HOST"), Port: smtpPort,
		User: os.Getenv("ULM_SMTP_USER"), Pass: os.Getenv("ULM_SMTP_PASS"), From: os.Getenv("ULM_SMTP_FROM"),
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	// The context is cancelled on Ctrl+C / SIGTERM, which triggers a
	// graceful shutdown inside server.Run.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return server.Run(ctx, server.Config{
		DataDir: *data, Listen: *listen, Retention: *retention, Retention1m: *retention1m, Retention1h: *retention1h, LogRetention: *logRetention, SecureCookies: *secure,
		PublicURL: *publicURL, SMTP: smtpCfg, BlockPrivateTargets: *blockPrivate, Log: log,
		TraceRetention: *traceRetention, TraceSampleRate: *sampleRate, OTLPGRPCListen: *otlpGRPC, OTLPHTTPListen: *otlpHTTP,
		BackupDir: *backupDir, BackupEvery: *backupEvery, BackupKeep: *backupKeep,
		TLS:    server.TLSOptions{Domains: splitList(*tlsDomains), Email: *tlsEmail, CertFile: *tlsCert, KeyFile: *tlsKey, HTTPListen: *httpListen},
		Signup: *signup, SaaS: *saas, Site: *sitePages, AppDomain: *appDomain, IngestDomain: *ingestDomain, TrustProxy: *trustProxy,
		StatusDomain: *statusDomain, Region: *region, LicenseServer: *licenseServer,
		LicenseSigningKey: os.Getenv("ULM_LICENSE_SIGNING_KEY"), // secret: environment only
		// Billing keys are secrets: environment only, never flags (flags show in ps).
		StripeKey: os.Getenv("ULM_STRIPE_SECRET_KEY"), StripeWebhookSecret: os.Getenv("ULM_STRIPE_WEBHOOK_SECRET"), StripeAPI: os.Getenv("ULM_STRIPE_API"),
	})
}

func openStore(dataDir string) (*sqlstore.Store, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, err
	}
	return sqlstore.Open(context.Background(), server.ConfigDBPath(dataDir))
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	data := dataFlag(fs)
	orgName := fs.String("org", "My Organisation", "organisation name")
	email := fs.String("email", "", "owner's email (required)")
	password := fs.String("password", os.Getenv("ULM_ADMIN_PASSWORD"), "owner's password (env ULM_ADMIN_PASSWORD; generated if empty)")
	fs.Parse(args)
	if *email == "" {
		return errors.New("-email is required")
	}

	store, err := openStore(*data)
	if err != nil {
		return err
	}
	defer store.Close()
	ctx := context.Background()
	if n, err := store.CountOrgs(ctx); err != nil {
		return err
	} else if n > 0 {
		return errors.New("already initialised (an organisation exists); use `key create` / `user create`")
	}

	pw := *password
	generated := pw == ""
	if generated {
		if pw, err = randomPassword(); err != nil {
			return err
		}
	}
	org, err := store.CreateOrg(ctx, *orgName, sqlstore.Slugify(*orgName))
	if err != nil {
		return err
	}
	u, err := store.CreateUser(ctx, org.ID, *email, pw, sqlstore.RoleOwner)
	if err != nil {
		return err
	}
	// The first user manages the whole server (plans, organisations, backups).
	if err := store.SetSuperAdmin(ctx, u.ID, true); err != nil {
		return err
	}
	key, _, err := store.CreateAPIKey(ctx, org.ID, "default", sqlstore.KindIngest)
	if err != nil {
		return err
	}

	fmt.Printf("Organisation %q created (id %d).\n\n", org.Name, org.ID)
	fmt.Printf("Dashboard login: %s\n", *email)
	if generated {
		fmt.Printf("Password:        %s   (generated: save it now)\n", pw)
	}
	fmt.Printf("\nIngest key (shown once, store it safely):\n  %s\n\n", key)
	fmt.Printf("Start an agent with:\n  ULM_SERVER=http://<this-server>:8080 ULM_API_KEY=%s ulm-agent\n", key)
	return nil
}

func cmdKeyCreate(args []string) error {
	fs := flag.NewFlagSet("key create", flag.ExitOnError)
	data := dataFlag(fs)
	org := fs.Int64("org", 1, "organisation id")
	name := fs.String("name", "default", "a label for the key")
	kind := fs.String("kind", sqlstore.KindIngest, "ingest or read")
	fs.Parse(args)
	store, err := openStore(*data)
	if err != nil {
		return err
	}
	defer store.Close()
	if _, err := store.GetOrg(context.Background(), *org); err != nil {
		return fmt.Errorf("organisation %d: %w", *org, err)
	}
	key, k, err := store.CreateAPIKey(context.Background(), *org, *name, *kind)
	if err != nil {
		return err
	}
	fmt.Printf("Created %s key %d (%q) for org %d. Shown once:\n%s\n", k.Kind, k.ID, k.Name, k.OrgID, key)
	return nil
}

func cmdKeyRevoke(args []string) error {
	fs := flag.NewFlagSet("key revoke", flag.ExitOnError)
	data := dataFlag(fs)
	org := fs.Int64("org", 1, "organisation id")
	id := fs.Int64("id", 0, "key id (required)")
	fs.Parse(args)
	store, err := openStore(*data)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.RevokeAPIKey(context.Background(), *org, *id); err != nil {
		return err
	}
	fmt.Printf("Revoked key %d. Running servers stop accepting it within 30 s.\n", *id)
	return nil
}

func cmdUserCreate(args []string) error {
	fs := flag.NewFlagSet("user create", flag.ExitOnError)
	data := dataFlag(fs)
	org := fs.Int64("org", 1, "organisation id")
	email := fs.String("email", "", "email (required)")
	password := fs.String("password", "", "password (generated if empty)")
	role := fs.String("role", "viewer", "owner, admin or viewer")
	super := fs.Bool("super-admin", false, "let the user manage the whole server (plans, organisations, backups)")
	fs.Parse(args)
	if *email == "" {
		return errors.New("-email is required")
	}
	store, err := openStore(*data)
	if err != nil {
		return err
	}
	defer store.Close()
	ctx := context.Background()
	if _, err := store.GetOrg(ctx, *org); err != nil {
		return fmt.Errorf("organisation %d: %w", *org, err)
	}

	// An existing account is added to the org (and promoted if asked).
	u, err := store.UserByEmail(ctx, *email)
	switch {
	case err == nil:
		if err := store.AddMember(ctx, *org, u.ID, *role); err != nil {
			return err
		}
		fmt.Printf("User %d (%s) already existed: added to org %d as %s (an existing membership keeps its role).\n", u.ID, u.Email, *org, *role)
	case errors.Is(err, sqlstore.ErrNotFound):
		pw := *password
		if pw == "" {
			if pw, err = randomPassword(); err != nil {
				return err
			}
			fmt.Printf("Generated password: %s\n", pw)
		}
		if u, err = store.CreateUser(ctx, *org, *email, pw, *role); err != nil {
			return err
		}
		fmt.Printf("Created user %d (%s, %s) in org %d.\n", u.ID, u.Email, *role, *org)
	default:
		return err
	}
	if *super {
		if err := store.SetSuperAdmin(ctx, u.ID, true); err != nil {
			return err
		}
		fmt.Println("The user is now a super-admin.")
	}
	return nil
}

func randomPassword() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// splitList splits a comma-separated flag value, dropping empty items.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// cmdProbe runs an uptime probe for a main server: it fetches the checks,
// runs them from this machine and reports back, so checks are confirmed
// from more than one region.
func cmdProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	serverURL := fs.String("server", os.Getenv("ULM_SERVER"), "main server URL, e.g. https://app.example.com (env ULM_SERVER)")
	debug := fs.Bool("debug", false, "debug logging")
	fs.Parse(args)
	// The token is a secret: environment only (flags show up in ps).
	token := os.Getenv("ULM_PROBE_TOKEN")
	if token == "" {
		return errors.New("set ULM_PROBE_TOKEN to the token from Admin → Probes")
	}
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return uptime.RunRemote(ctx, uptime.RemoteConfig{Server: *serverURL, Token: token, Log: log})
}
