# Ulmetry

A fast, self-hosted monitoring platform (Datadog / New Relic style): host metrics, logs, APM traces, uptime checks and alerts. Later it becomes a multi-tenant SaaS at `app.aivapour.com`.

**The full design is in `docs/PLAN.md`. Read it before starting any milestone, and follow it.** If something in the plan turns out to be wrong or impractical, stop and say so, explain why, and propose the change. Don't silently deviate from it.

## About the owner

- 19 years of development experience (PHP, Python, servers), but **new to Go**. Write idiomatic but readable Go: clear names, short functions, a comment wherever Go-specific behaviour is non-obvious (goroutines, channels, interfaces, `defer`, `sync.Pool`).
- After each milestone, give a short plain-language summary: what was built, how to run it, how to test it, and what's next.

## Stack (fixed: don't swap without asking)

- Go (latest stable), one module: `github.com/praveshphp/ulmetry` (GitHub repo `praveshphp/Ulmetry`, not created yet). Binaries: `ulm-agent`, `ulm-server`
- Agent → server: Protobuf + zstd over HTTP/2
- Metrics: Prometheus TSDB library (`github.com/prometheus/prometheus/tsdb`), embedded
- Logs/traces: own segment store (zstd blocks + bloom filters) with a Pebble index (`github.com/cockroachdb/pebble/v2`, the maintained major version)
- Config DB: SQLite via `modernc.org/sqlite` (pure Go, **no CGO**)
- Dashboard: Preact + uPlot in `web/`, built with Vite, embedded with `go:embed`
- No external services required to run: no Postgres, Redis, Elasticsearch or ClickHouse

## Non-negotiable rules

1. **Multi-tenant from day one.** Every stored record and every query carries `org_id`. The server resolves `org_id` from the API key; it is never trusted from the client. Per-org data folder: `<data>/orgs/<org_id>/`.
2. **Speed first** (see "Performance targets" in the plan): no ORM, no reflection on hot paths, reuse buffers, batch writes, and every query is bounded by a time range and a limit.
3. **Agent stays tiny:** parse `/proc` directly (no gopsutil); target < 15 MB RAM.
4. Static binaries: `CGO_ENABLED=0`, Linux amd64 + arm64.
5. Secrets (API keys, SMTP, Telegram tokens) come from env vars or the config file, never hard-coded. Store API keys hashed.
6. Tests for parsers, storage and API handlers; benchmarks (`go test -bench`) for ingest and query hot paths.

## Workflow

- Build **one milestone at a time**, in the order in the plan. Each milestone must end runnable.
- Before coding a milestone, write a short task list and confirm it with the owner.
- Keep a `Makefile` with: `make build`, `make test`, `make run-server`, `make run-agent`, `make web`, `make release`.
- Commit at sensible checkpoints, with clear messages.
- Update `docs/PLAN.md` when a design decision changes, and add a dated line to `docs/CHANGELOG.md` per milestone.

## Local development

- The owner develops on Windows. Use **WSL2 (Ubuntu)** or Docker for running the agent, since it reads Linux `/proc`. The server can run anywhere.
- Toolchain: Go is installed on **Windows** (`C:\Program Files\Go`), not inside WSL. `make` is GNU make via winget. Build on Windows and cross-compile the agent (`GOOS=linux CGO_ENABLED=0`), then run the Linux binary in WSL from `/mnt/d/pulsewatch`. Keep Linux-only syscalls in `_linux.go` files so `go test ./...` also passes on Windows.
- Default ports in dev: server HTTP `8080`, OTLP gRPC `4317`, OTLP HTTP `4318`. In production, everything goes behind 443 on `app.aivapour.com` / `ingest.aivapour.com`.
