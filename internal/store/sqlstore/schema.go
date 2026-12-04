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
}
