package sqlstore

// migrations are applied in order, once each. Never edit a migration that
// has shipped; add a new one instead. The index in this slice + 1 is the
// version number stored in schema_migrations.
var migrations = []string{
	// 1: milestone 1 — orgs, users, API keys, sessions, hosts.
	`
CREATE TABLE orgs (
	id         INTEGER PRIMARY KEY,
	name       TEXT    NOT NULL,
	slug       TEXT    NOT NULL UNIQUE,
	created_at INTEGER NOT NULL
);

-- Milestone 7 moves users to a memberships table (one user, many orgs).
CREATE TABLE users (
	id            INTEGER PRIMARY KEY,
	org_id        INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	email         TEXT    NOT NULL UNIQUE COLLATE NOCASE,
	password_hash TEXT    NOT NULL,
	role          TEXT    NOT NULL CHECK (role IN ('owner', 'admin', 'viewer')),
	created_at    INTEGER NOT NULL
);

-- Only the SHA-256 of a key is stored. prefix is the first characters of
-- the key, shown in the UI so people can tell keys apart.
CREATE TABLE api_keys (
	id           INTEGER PRIMARY KEY,
	org_id       INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	name         TEXT    NOT NULL,
	kind         TEXT    NOT NULL CHECK (kind IN ('ingest', 'read')),
	key_hash     BLOB    NOT NULL UNIQUE,
	prefix       TEXT    NOT NULL,
	created_at   INTEGER NOT NULL,
	last_used_at INTEGER,
	revoked_at   INTEGER
);
CREATE INDEX api_keys_org ON api_keys(org_id);

CREATE TABLE sessions (
	token_hash BLOB    PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	org_id     INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE INDEX sessions_expiry ON sessions(expires_at);

-- A host is identified by (org_id, machine_id); hostname is display only.
CREATE TABLE hosts (
	id               INTEGER PRIMARY KEY,
	org_id           INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	machine_id       TEXT    NOT NULL,
	hostname         TEXT    NOT NULL,
	os               TEXT    NOT NULL DEFAULT '',
	kernel           TEXT    NOT NULL DEFAULT '',
	arch             TEXT    NOT NULL DEFAULT '',
	agent_version    TEXT    NOT NULL DEFAULT '',
	cpu_cores        INTEGER NOT NULL DEFAULT 0,
	mem_total_bytes  INTEGER NOT NULL DEFAULT 0,
	boot_time        INTEGER NOT NULL DEFAULT 0,
	interval_seconds INTEGER NOT NULL DEFAULT 10,
	first_seen_at    INTEGER NOT NULL,
	last_seen_at     INTEGER NOT NULL,
	UNIQUE (org_id, machine_id)
);
`,
	// 2: milestone 3 — uptime checks, incidents, alerting, status page.
	`
ALTER TABLE orgs ADD COLUMN status_page INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orgs ADD COLUMN status_title TEXT NOT NULL DEFAULT '';
ALTER TABLE orgs ADD COLUMN defaults_seeded INTEGER NOT NULL DEFAULT 0;

CREATE TABLE checks (
	id                INTEGER PRIMARY KEY,
	org_id            INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	name              TEXT    NOT NULL,
	kind              TEXT    NOT NULL CHECK (kind IN ('http', 'tcp', 'ping')),
	target            TEXT    NOT NULL,
	interval_seconds  INTEGER NOT NULL DEFAULT 60,
	timeout_seconds   INTEGER NOT NULL DEFAULT 10,
	http_method       TEXT    NOT NULL DEFAULT 'GET',
	expected_status   TEXT    NOT NULL DEFAULT '200-399',
	keyword           TEXT    NOT NULL DEFAULT '',
	follow_redirects  INTEGER NOT NULL DEFAULT 1,
	failures_to_alert INTEGER NOT NULL DEFAULT 2,
	public            INTEGER NOT NULL DEFAULT 0,
	enabled           INTEGER NOT NULL DEFAULT 1,
	created_at        INTEGER NOT NULL
);
CREATE INDEX checks_org ON checks(org_id);

-- An incident is one stretch of downtime of a check.
CREATE TABLE incidents (
	id         INTEGER PRIMARY KEY,
	org_id     INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	check_id   INTEGER NOT NULL REFERENCES checks(id) ON DELETE CASCADE,
	started_at INTEGER NOT NULL,
	ended_at   INTEGER,
	error      TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX incidents_check ON incidents(check_id, started_at);

-- config is the channel's settings as encrypted JSON (see internal/secrets).
CREATE TABLE channels (
	id         INTEGER PRIMARY KEY,
	org_id     INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	name       TEXT    NOT NULL,
	kind       TEXT    NOT NULL CHECK (kind IN ('telegram', 'email', 'slack', 'discord', 'webhook')),
	config     BLOB    NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX channels_org ON channels(org_id);

-- config is plain JSON (no secrets), shaped by kind.
CREATE TABLE alert_rules (
	id             INTEGER PRIMARY KEY,
	org_id         INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	name           TEXT    NOT NULL,
	kind           TEXT    NOT NULL CHECK (kind IN ('metric', 'host_down', 'log', 'uptime', 'tls')),
	config         TEXT    NOT NULL DEFAULT '{}',
	for_seconds    INTEGER NOT NULL DEFAULT 0,
	repeat_seconds INTEGER NOT NULL DEFAULT 0,
	severity       TEXT    NOT NULL DEFAULT 'critical' CHECK (severity IN ('warning', 'critical')),
	enabled        INTEGER NOT NULL DEFAULT 1,
	created_at     INTEGER NOT NULL
);
CREATE INDEX alert_rules_org ON alert_rules(org_id);

CREATE TABLE rule_channels (
	rule_id    INTEGER NOT NULL REFERENCES alert_rules(id) ON DELETE CASCADE,
	channel_id INTEGER NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
	PRIMARY KEY (rule_id, channel_id)
);

-- One row per pending or firing alert instance (e.g. rule 3 on host 7).
CREATE TABLE alert_states (
	org_id        INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	rule_id       INTEGER NOT NULL REFERENCES alert_rules(id) ON DELETE CASCADE,
	instance      TEXT    NOT NULL,
	state         TEXT    NOT NULL CHECK (state IN ('pending', 'firing')),
	since         INTEGER NOT NULL,
	fired_at      INTEGER NOT NULL DEFAULT 0,
	last_notified INTEGER NOT NULL DEFAULT 0,
	value         REAL    NOT NULL DEFAULT 0,
	summary       TEXT    NOT NULL DEFAULT '',
	host_id       INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (rule_id, instance)
);

CREATE TABLE alert_events (
	id        INTEGER PRIMARY KEY,
	org_id    INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	rule_id   INTEGER REFERENCES alert_rules(id) ON DELETE SET NULL,
	rule_name TEXT    NOT NULL,
	severity  TEXT    NOT NULL,
	instance  TEXT    NOT NULL,
	event     TEXT    NOT NULL CHECK (event IN ('firing', 'resolved', 'reminder')),
	at        INTEGER NOT NULL,
	value     REAL    NOT NULL DEFAULT 0,
	summary   TEXT    NOT NULL DEFAULT '',
	silenced  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX alert_events_org ON alert_events(org_id, id);

-- A silence mutes notifications for one rule and/or one host (0 = any).
CREATE TABLE silences (
	id         INTEGER PRIMARY KEY,
	org_id     INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	rule_id    INTEGER NOT NULL DEFAULT 0,
	host_id    INTEGER NOT NULL DEFAULT 0,
	reason     TEXT    NOT NULL DEFAULT '',
	starts_at  INTEGER NOT NULL,
	ends_at    INTEGER NOT NULL,
	created_by TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX silences_org ON silences(org_id, ends_at);

CREATE TABLE notifications (
	id         INTEGER PRIMARY KEY,
	org_id     INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	channel_id INTEGER REFERENCES channels(id) ON DELETE SET NULL,
	event_id   INTEGER REFERENCES alert_events(id) ON DELETE SET NULL,
	status     TEXT    NOT NULL CHECK (status IN ('sent', 'failed')),
	error      TEXT    NOT NULL DEFAULT '',
	attempts   INTEGER NOT NULL DEFAULT 1,
	at         INTEGER NOT NULL
);
CREATE INDEX notifications_org ON notifications(org_id, id);
`,
	// 3: milestone 4 — rebuild alert_rules without the CHECK on kind.
	// Runs as Go code: see goMigrations in store.go.
	`-- go migration 3`,

	// 4: milestone 6 — remote agent config: org-wide (host_id 0) and per host.
	`
CREATE TABLE agent_configs (
    org_id     INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    host_id    INTEGER NOT NULL DEFAULT 0,
    yaml       TEXT    NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (org_id, host_id)
) WITHOUT ROWID;
`,

	// 5: milestone 6 — custom dashboards; the panel layout is JSON (the
	// same document as export/import).
	`
CREATE TABLE dashboards (
    id         INTEGER PRIMARY KEY,
    org_id     INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    name       TEXT    NOT NULL,
    spec       TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX dashboards_org ON dashboards(org_id, name);
`,

	// 6: milestone 7 — memberships, plans, invites, tokens, 2FA, usage.
	// Runs as Go code: see migrateAccounts in accounts.go.
	`-- go migration 6`,

	// 7: milestone 8 — plan prices, Stripe billing state, status pages on
	// customers' own domains.
	`
ALTER TABLE plans ADD COLUMN currency TEXT NOT NULL DEFAULT 'usd';
ALTER TABLE plans ADD COLUMN price_monthly INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN price_per_host INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN included_hosts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN price_per_log_gb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN included_log_gb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN price_per_million_spans INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN included_million_spans INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN stripe_prices TEXT NOT NULL DEFAULT '{}';

ALTER TABLE orgs ADD COLUMN stripe_customer TEXT NOT NULL DEFAULT '';
ALTER TABLE orgs ADD COLUMN stripe_subscription TEXT NOT NULL DEFAULT '';
ALTER TABLE orgs ADD COLUMN billing_status TEXT NOT NULL DEFAULT '';
ALTER TABLE orgs ADD COLUMN past_due_since INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orgs ADD COLUMN status_domain TEXT NOT NULL DEFAULT '';
ALTER TABLE orgs ADD COLUMN status_domain_verified INTEGER NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX orgs_status_domain ON orgs(status_domain) WHERE status_domain != '';

-- Server-wide key/value settings (e.g. the Stripe meters made once).
CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
) WITHOUT ROWID;

-- Days whose usage was reported to Stripe, so a restart never reports twice.
CREATE TABLE billing_reports (
    org_id INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    day    INTEGER NOT NULL,
    PRIMARY KEY (org_id, day)
) WITHOUT ROWID;

-- Stripe webhook events already handled (Stripe may deliver one twice).
CREATE TABLE billing_events (
    id          TEXT PRIMARY KEY,
    received_at INTEGER NOT NULL
) WITHOUT ROWID;
`,
	// 8: milestone 9 — plan-based retention, log scrubbing, trial reminders,
	// terms acceptance, remote probe regions, legal documents.
	`
ALTER TABLE plans ADD COLUMN metric_days INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN log_days INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN trace_days INTEGER NOT NULL DEFAULT 0;

-- Bit flags of what is scrubbed from logs and spans at ingest (see internal/scrub).
ALTER TABLE orgs ADD COLUMN scrub INTEGER NOT NULL DEFAULT 0;
-- Trial reminder emails: the trial end they were sent for and the smallest
-- "days before" already sent, so a reminder goes out once per threshold.
ALTER TABLE orgs ADD COLUMN trial_reminded_for INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orgs ADD COLUMN trial_reminded_days INTEGER NOT NULL DEFAULT 0;

ALTER TABLE users ADD COLUMN terms_version INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN terms_accepted_at INTEGER NOT NULL DEFAULT 0;

-- Uptime probes in other regions. The token is stored as a SHA-256 hash.
CREATE TABLE probes (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL UNIQUE,
    token_hash BLOB    NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    last_seen  INTEGER NOT NULL DEFAULT 0,
    version    TEXT    NOT NULL DEFAULT ''
);

-- Privacy policy, terms and DPA: every published version is kept.
CREATE TABLE legal_docs (
    kind         TEXT    NOT NULL CHECK (kind IN ('privacy', 'terms', 'dpa')),
    version      INTEGER NOT NULL,
    body         TEXT    NOT NULL,
    published_at INTEGER NOT NULL,
    PRIMARY KEY (kind, version)
) WITHOUT ROWID;
`,

	// 9: sessions may have no org (org_id 0): a user who left or lost their
	// last org can still sign in, and deleting an org no longer signs its
	// members out (their sessions move to another of their orgs). The
	// foreign key on org_id made both fail. Existing sessions are kept.
	`
CREATE TABLE sessions_new (
    token_hash BLOB    PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    org_id     INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);
INSERT INTO sessions_new SELECT token_hash, user_id, org_id, created_at, expires_at FROM sessions;
DROP TABLE sessions;
ALTER TABLE sessions_new RENAME TO sessions;
CREATE INDEX sessions_expiry ON sessions(expires_at);
CREATE INDEX sessions_user ON sessions(user_id);
`,

	// 10: milestone 10 — self-hosted licences. On app.aivapour.com: the
	// licences sold or given to organisations, and the self-hosted servers
	// that check in daily. A key itself is not stored: it is signed again
	// from the row whenever needed (Ed25519 signatures are deterministic).
	`
CREATE TABLE licenses (
    id                  INTEGER PRIMARY KEY,
    org_id              INTEGER NOT NULL DEFAULT 0,   -- 0 = issued by hand without an organisation
    customer            TEXT    NOT NULL,
    email               TEXT    NOT NULL,
    kind                TEXT    NOT NULL CHECK (kind IN ('free', 'monthly', 'yearly', 'manual')),
    hosts               INTEGER NOT NULL,             -- hosts one server may monitor
    free_hosts          INTEGER NOT NULL DEFAULT 0,   -- of which free (kept when a paid licence was bought)
    expires_at          INTEGER NOT NULL,
    status              TEXT    NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'canceled', 'revoked')),
    stripe_subscription TEXT    NOT NULL DEFAULT '',
    note                TEXT    NOT NULL DEFAULT '',
    created_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL
);
CREATE INDEX licenses_org ON licenses(org_id);
CREATE UNIQUE INDEX licenses_sub ON licenses(stripe_subscription) WHERE stripe_subscription != '';

-- Self-hosted servers seen by the daily check-in. No host names, metrics
-- or logs: only what is needed to see who runs Ulmetry and how much.
CREATE TABLE license_installs (
    install_id TEXT    PRIMARY KEY,
    license_id INTEGER NOT NULL DEFAULT 0,   -- 0 = no key yet (first 14 days)
    version    TEXT    NOT NULL DEFAULT '',
    os         TEXT    NOT NULL DEFAULT '',
    hosts      INTEGER NOT NULL DEFAULT 0,
    orgs       INTEGER NOT NULL DEFAULT 0,
    first_seen INTEGER NOT NULL,
    last_seen  INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX license_installs_license ON license_installs(license_id);
`,

	// 11: milestone 11 — growth. Where each sign-up came from ("direct"
	// when no ref/utm_source; "" for orgs created in the dashboard or
	// before this migration, which Admin → Growth leaves out), and how
	// many "connect your first server" emails were sent.
	`
ALTER TABLE orgs ADD COLUMN signup_source TEXT NOT NULL DEFAULT '';
ALTER TABLE orgs ADD COLUMN onboard_mailed INTEGER NOT NULL DEFAULT 0;
CREATE INDEX orgs_created ON orgs(created_at);
`,
}
