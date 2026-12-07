# Ulmetry — Lightweight Monitoring Platform: Architecture Plan

Dec 4, 2026 · Pravesh Singh

## Goals and scope

Ulmetry v1 ships as two Go binaries: a tiny agent for each host and one server. It covers host metrics, logs, APM traces, and uptime with alerts. It needs no external database, so a 2 vCPU / 4 GB VPS can run it.

**In scope for v1**

- Host metrics: CPU, RAM, disk, network, load, top processes, Docker container stats
- Logs: file and container log shipping, live tail, full-text and label search
- APM: OpenTelemetry traces from PHP/WordPress and Python apps, plus auto-derived latency, throughput and error-rate metrics per route
- Uptime: HTTP, TCP and ping checks, TLS-expiry warnings
- Alerts: threshold rules sent to Telegram, Email, Slack or a webhook
- One web dashboard with login; multi-tenant ready from day one (every record carries an org_id, API keys are per org)

**Not in v1**

- Signup, billing and multi-region probes (built in the SaaS phase, milestones 7–9)
- Real-user monitoring (browser JS), synthetic browser tests, profiling
- Kubernetes operator, anomaly detection/ML, custom query language (v1 uses filter builders + a small PromQL subset)

## Architecture

All data flows one way. Agents and instrumented apps push data into a single `ulm-server` process, which stores it in embedded engines and serves the dashboard, alerts and API from the same binary.

```
 Your servers                          ulm-server (one Go binary)                    Outputs
 ┌────────────────────┐   push   ┌──────────────────────────────────────┐
 │ ulm-agent           │────────▶ │ Ingest: HTTP/2 Protobuf · OTLP       │
 │ host+Docker, logs  │          └──────────────────┬───────────────────┘
 ├────────────────────┤                            ▼
 │ Your apps (OTel)   │────────▶ ┌──────────────────────────────────────┐
 │ PHP · WP · Python  │          │ Embedded storage                     │
 ├────────────────────┤          │  Prometheus TSDB: metrics, RED       │
 │ Websites + ports   │◀─probes─ │  Segments + bloom: logs, traces      │
 └────────────────────┘          │  SQLite: orgs, users, hosts, rules   │
            ▲                    └───────┬──────────────┬───────────────┘
            │                            ▼              ▼
            │           ┌────────────────┐  ┌─────────────────┐
            └───────────│ Uptime checker │  │ Alert engine    │──────▶ Telegram / Email /
                        └────────────────┘  └─────────────────┘        Slack / webhooks
                        ┌──────────────────────────────────────┐
                        │ Query API + dashboard (Preact+uPlot) │──────▶ You (browser)
                        └──────────────────────────────────────┘
```

The server pulls only uptime probes, so agents need no inbound ports and work behind NAT or firewalls.

## Agent design

The agent (`ulm-agent`) is a single static Go binary that reads the kernel directly, batches everything, and ships once every 10 seconds. The target is under 15 MB RAM and under 0.5% of one CPU core.

| Collector | Source | Default interval | Notes |
| --- | --- | --- | --- |
| Host metrics | `/proc/stat`, `/proc/meminfo`, `/proc/diskstats`, `/proc/net/dev`, `statfs` | 10 s | Parsed by hand, no gopsutil, so allocations stay near zero |
| Processes | `/proc/<pid>/stat` | 30 s | Top 15 by CPU and by RAM only |
| Docker | Docker Engine API over `/var/run/docker.sock` | 10 s | CPU, memory, network and restarts per container; container logs via the same socket |
| Log files | stat polling (1 s) with saved offsets | streamed | Handles rotation; built-in parsers for Nginx/Apache/OpenLiteSpeed access logs, PHP error log, JSON, plain text |
| Local checks | TCP/HTTP probe from the host | 30 s | Optional, for services not reachable from the server |

**Shipping**

- Batches are encoded as Protobuf, compressed with zstd, and sent over HTTP/2 to the server's ingest endpoint, authenticated with a per-host API key
- If the server is down, batches spill to a capped disk buffer (default 200 MB) and replay in order when it returns
- Config is one YAML file; the server can push config updates, such as new log paths, on the next heartbeat
- Install: `curl -sSL https://<your-server>/install.sh | sudo bash -s <API_KEY>` sets up a systemd unit

## Ingestion and storage

Each data type gets the storage engine that suits it, and all of them are embedded in the server process. There is no Postgres, Elasticsearch or ClickHouse to run.

| Data | Engine (embedded, pure Go) | Why | Default retention |
| --- | --- | --- | --- |
| Metrics + APM RED metrics | Prometheus TSDB library | Gorilla compression (~1–2 bytes/sample), proven at high scale, fast range queries | Raw 15 days; 1-min rollups 90 days; 1-hour rollups 1 year |
| Logs | Own append-only segments: zstd-compressed blocks + per-block token bloom filters, label index in Pebble | Search skips most blocks without opening them; same idea as Loki/VictoriaLogs, no heavy full-text index | 7 days |
| Traces (spans) | Same segment store, keyed by trace ID, with a Pebble index on service, route, status and duration | Looking up a trace by ID or finding slow/error traces stays fast | 3 days |
| Config: orgs, users, API keys, hosts, checks, alert rules | SQLite (modernc, no CGO) | Small relational data; a single file is easy to back up | Forever |

**Ingest path**

1. The HTTP/2 handler decodes Protobuf and validates the API key against an in-memory map. It does no disk I/O.
2. Records go into per-type ring buffers. Writer goroutines flush them every second or at 5 MB, whichever comes first.
3. A write-ahead log (WAL) makes each flush crash-safe. Old data is compacted and downsampled in the background.
4. At ingest, trace spans also update in-memory RED counters (rate, errors, duration histogram) per service/route. Those counters flush to the TSDB every 10 s, so APM charts never scan raw spans.

All paths live under one data directory, `/var/lib/ulmetry`. Each org gets its own subfolder (`/var/lib/ulmetry/orgs/<org_id>/`), so customers' data never mixes, and deleting a customer deletes one folder. Backup means a snapshot of the data directory.

## APM and traces

Ulmetry writes no language agents of its own. The server exposes a standard OpenTelemetry (OTLP) receiver on ports 4317 (gRPC) and 4318 (HTTP). Any app instrumented with OpenTelemetry can send traces there, so the official open-source instrumentation does the work.

| App type | How to instrument | Requirement | Fallback when it can't |
| --- | --- | --- | --- |
| PHP / CakePHP | OpenTelemetry PHP extension + SDK via Composer, plus PDO/HTTP-client auto-instrumentation | PHP 8.0+ ([OpenTelemetry docs](https://opentelemetry.io/docs/zero-code/php/)) | Access-log APM (below) |
| WordPress | `open-telemetry/opentelemetry-auto-wordpress`, loaded via `auto_prepend_file` | PHP 8.1+; the package is marked experimental ([Packagist](https://packagist.org/packages/open-telemetry/opentelemetry-auto-wordpress)) | Access-log APM (below) |
| Python (FastAPI, Flask, Django, scripts) | `opentelemetry-instrument python app.py`, with zero code changes | Python 3.8+ | `ulmetry` helper package for custom spans in bots and pipelines |

**Access-log APM (no code changes, works on any PHP version)**

The agent parses Nginx, Apache or OpenLiteSpeed access logs that include request time (Nginx `$request_time` in seconds, Apache and LiteSpeed `%D` in microseconds). From those lines it derives per-route throughput, error rate (5xx/4xx) and p50/p95/p99 latency, and it normalises URLs (`/post/123` → `/post/:id`). This gives most of the dashboard value without touching the app. Traces add what the logs can't show: slow SQL queries and outbound calls inside each request.

**What the APM screens show**

- Services list: requests/min, error %, p95 latency, with a sparkline for each
- Endpoint table per service, sorted by total time spent (calls × avg latency), so you find the slowest pages
- Trace waterfall: spans for SQL, HTTP calls and cache, with the slow span highlighted
- Click through from a trace to the logs of the same request (matched by trace ID), and from a slow endpoint to its traces
- Sampling: keep 100% of error traces and slow traces (> p95); keep 10% of the rest (configurable) to cap storage

## Alerts and uptime checks

The alert engine runs inside the server and evaluates every rule every 30 seconds against in-memory recent data. Most alerts fire within a minute of the condition and touch no disk.

| Rule type | Example | Evaluated on |
| --- | --- | --- |
| Metric threshold | CPU > 90% for 5 min on any host; disk free < 10% | Last-15-min metric cache |
| Host down | No agent heartbeat for 2 min | Heartbeat table |
| Log match | > 20 lines matching `PHP Fatal error` in 5 min | Counters kept at ingest |
| APM | Error rate > 5% or p95 > 1.5 s on `/checkout` for 5 min | RED counters |
| Uptime | 2 failed checks in a row from the server | Checker results |
| TLS / domain | Certificate expires in < 14 days | Daily check |
| Container | Container restarted > 3 times in 10 min | Docker stats |

**Uptime checker**

- HTTP(S): status code, response time, optional keyword in the body, redirect handling
- TCP port and ICMP ping (e.g. MySQL 3306, Redis 6379)
- Intervals from 30 s to 5 min, run by a goroutine pool so 1,000+ checks cost little CPU
- Optional public status page, read-only at `/status`

**Notifications**

- Channels: Telegram bot, Email (SMTP), Slack webhook, Discord webhook, generic JSON webhook
- States: firing → resolved, with one message on each change. Repeat reminders are configurable (e.g. every 30 min), so alerts don't flood
- Silences/maintenance windows per host or rule, plus a test button for each channel

## Multi-tenancy and SaaS

Third parties can use Ulmetry the way they use Datadog: they sign up, get API keys, send their data to your ingest domain, and see only their own data. v1 builds the multi-tenant data model; the SaaS phase (milestones 7–9) adds signup, billing and probe regions on top.

**How a customer connects**

1. Signs up at `app.aivapour.com`, which creates their organisation (org).
2. Gets a write-only ingest key and an optional read key for the API.
3. Connects whatever fits their setup:
   - Own servers/VPS: one-line agent installer with their key
   - Apps: two `OTEL_...` environment variables pointing at `ingest.aivapour.com`
   - Website only: an uptime check, with nothing installed
   - Shared hosting/WordPress with no server access: the Ulmetry WordPress plugin, which sends page timings and PHP errors over HTTPS
4. Logs in to dashboards, logs, APM and alerts scoped to their org.
5. Pays by usage: hosts, log GB, traces, uptime checks.

| Area | Design |
| --- | --- |
| Isolation | org_id resolved from the API key at ingest, never sent by the client; one storage subfolder per org; every query is filtered by the session's org |
| Accounts | Users, orgs, invites, roles (owner / admin / viewer), password reset, 2FA |
| Keys | Ingest keys (write-only) and read keys, revocable, with a per-key last-used time |
| Fair use | Per-org rate limits and quotas at ingest; over-quota data is dropped with a dashboard warning, so one noisy customer can't slow the others |
| Domains | `app.` dashboard, `ingest.` agents + OTLP on 443, customer status pages on their own domain via CNAME with automatic TLS |
| Uptime probes | Probe workers in 2–3 regions; a check alerts only when 2+ regions fail; minimum interval 30 s, to block abuse |
| Billing | Beta: Free and Paid plans side by side (Paid billed by usage through Stripe). Public launch: the Free plan becomes a 30-day free trial. Retention is set by plan (e.g. Free: 1 day of logs; Paid: 7–30 days). Plans, limits (hosts, log GB, retention, uptime checks), prices and trial length are all editable from a super-admin backend, with no code change or redeploy. The pricing model is configurable there too: each plan can combine a flat monthly fee, a per-host price and per-GB log/trace overage, so the model can change after the beta without new code |
| Privacy and legal | TLS everywhere, encryption at rest, optional scrubbing of emails/IPs/tokens from logs at ingest, privacy policy, terms, GDPR data-processing agreement |
| Scale-out | Single server first. When load requires, split into ingest / storage / query nodes or move storage to ClickHouse or VictoriaMetrics; org_id everywhere keeps that move mechanical |

## Dashboard and query API

The dashboard is a small single-page app compiled into the server binary (`go:embed`), so nothing extra is deployed. It is built with Preact + uPlot. uPlot draws 100k+ points in milliseconds, where heavier chart libraries stall.

**Screens**

1. Overview: every host as a tile (CPU / RAM / disk colour), firing alerts, and uptime status at a glance
2. Host detail: metric charts, top processes, containers, and that host's recent logs
3. Logs: label filters (host, file, level, service) + text search, a histogram of matches over time, and live tail over Server-Sent Events
4. APM: services → endpoints → traces waterfall (see APM section)
5. Uptime: checks list with response-time charts and incident history
6. Alerts: rules, channels, silences, alert history
7. Custom dashboards: drag-and-drop panels saved as JSON, so they can be exported and imported

**Query API** (JSON over HTTP; the dashboard uses the same API, so you can script it too)

| Endpoint | Purpose |
| --- | --- |
| `GET /api/v1/metrics/query_range` | Metric series; supports a PromQL subset: `rate`, `sum by`, `avg`, `max`, `quantile` |
| `GET /api/v1/logs/search` | Filters + text, newest first, cursor pagination |
| `GET /api/v1/logs/tail` (Server-Sent Events) | Live stream with filters |
| `GET /api/v1/apm/services`, `/endpoints`, `/traces/{id}` | APM views |
| `GET/POST /api/v1/checks`, `/alerts`, `/hosts` | Configuration (CRUD) |

Time ranges choose their resolution automatically: up to 6 h reads raw data, up to 7 days reads 1-min rollups, and longer ranges read 1-hour rollups. A chart therefore always draws about 300–1,000 points, whatever range you pick. Recent query results are cached for 10 s, so many open tabs stay cheap.

## Performance targets

The numbers below are design targets for a 2 vCPU / 4 GB server. Milestone 6 measured each one: see [BENCHMARKS.md](BENCHMARKS.md) (all met).

| Target | Value | How it's met |
| --- | --- | --- |
| Agent footprint | < 15 MB RAM, < 0.5% of one core | Direct `/proc` parsing, reused buffers, 10 s batching |
| Metric ingest | 100k samples/s | Prometheus TSDB head block in memory, WAL, batched writes |
| Log ingest | 20k lines/s | Append-only zstd blocks; no per-word index at write time |
| Dashboard chart load (24 h, 10 series) | p95 < 200 ms | Rollups + automatic resolution + 10 s result cache |
| Log search (7 days, text match) | p95 < 1 s | Bloom filters skip most blocks; parallel scan across cores |
| Trace lookup by ID | < 50 ms | Pebble key index |
| Alert latency | < 60 s from condition to notification | 30 s evaluation on in-memory data |
| Server idle RAM | < 300 MB with 20 hosts | Bounded caches, mmap'd TSDB blocks |
| Disk use | ~1 GB per host per month (metrics + 7-day logs at a moderate rate) | Gorilla + zstd compression, retention + downsampling |

**Speed rules for the codebase**

- No ORM and no reflection on hot paths; Protobuf on the wire, never JSON between agent and server
- `sync.Pool` for buffers, with allocation benchmarks (`go test -bench`) in CI for ingest and query paths
- Every query takes a time range and a row limit, so no API call can scan everything
- `pprof` endpoint behind admin auth, so the tool can profile itself

## Repo layout, deployment and milestones

The project is one Go monorepo that builds two binaries, a Docker image and an install script. Each milestone below ends in something you can run and use.

```
ulmetry/
  cmd/ulm-agent/        agent main
  cmd/ulm-server/       server main
  internal/agent/      collectors: host, proc, docker, logtail, checks
  internal/ingest/     HTTP/2 + OTLP receivers, ring buffers
  internal/store/      tsdb wrapper, logstore (segments + bloom), tracestore, sqlite config
  internal/query/      metrics (PromQL subset), log search, APM views
  internal/alert/      rule engine, notifiers
  internal/uptime/     checker pool
  internal/api/        REST handlers (live tail over Server-Sent Events), auth
  proto/               agent ↔ server Protobuf schema
  web/                 Preact + uPlot dashboard (embedded at build)
  deploy/              install.sh, systemd units, docker-compose.yml
  bench/               load generators + benchmark scripts
```

**Deployment**

- Server: `docker compose up -d`, or the single binary under systemd. Data lives in `/var/lib/ulmetry`, with a 7-day self-signed TLS certificate or Let's Encrypt via autocert
- Agent: the one-line installer per host (systemd), or a Docker container with `/proc`, `/sys` and the Docker socket mounted read-only
- It can sit behind your existing OpenLiteSpeed as a reverse proxy, or run on its own port

**Milestones**

1. **Core metrics.** Agent host metrics → server TSDB → overview + host pages, on a multi-tenant data model from day one (org_id on every record, per-org keys; you are the first org).
2. **Logs.** File and Docker log shipping, log store, search + live tail.
3. **Uptime + alerts.** Checker, rule engine, Telegram/Email/Slack notifications.
4. **Docker metrics + access-log APM.** Per-container stats, route latency from OpenLiteSpeed/Nginx logs.
5. **OTLP traces.** Receiver, trace store, RED metrics, APM screens, trace ↔ log links; PHP and Python setup guides.
6. **Hardening.** Benchmarks against the performance targets, retention/downsampling jobs, backups, custom dashboards, docs.
7. **SaaS accounts.** Signup, orgs, invites, roles, 2FA, per-org quotas and rate limits, super-admin backend (manage plans, limits, trials, orgs; extend a trial; suspend an org), `app.` / `ingest.` domains.
8. **Customer onboarding + beta with Free and Paid plans.** WordPress plugin, uptime-only accounts, public status pages on custom domains; Stripe usage billing live for the Paid plan; invite a few friendly sites.
9. **Public launch: free trial replaces the Free plan.** Free plan becomes a 30-day trial (existing Free users get advance notice and an upgrade offer), plan-based retention, probes in 2–3 regions, log scrubbing, privacy policy / terms / DPA.
10. **Self-hosted licensing.** Every self-hosted server needs a licence key from app.aivapour.com: free for 1 host (switchable), paid per extra host monthly or yearly through Stripe, keys issued by hand for special cases. Daily check-in so we see who runs Ulmetry; offline-verifiable signed keys; no kill switch.
11. **Focus and growth tools.** Admin → Website (who the home page speaks to, headline, which product pages are featured and in what order, optional pages), `/for-agencies` and comparison pages, a shareable read-only demo at `/demo`, Admin → Growth (sign-ups by `ref`/`utm_source` → connected a server → still sending after 14 days → paying), and "connect your first server" emails to new sign-ups (switchable). Nothing is removed from the product.
12. **Agency features.** Clients (tag servers, checks and status pages with a client and filter by it), a monthly report per client (uptime %, response time, incidents, server health) by email or link, and white-label status pages (logo, colours, "Powered by Ulmetry" hidden where the plan allows it).
13. **Scale-out (when load needs it).** Separate ingest, storage and query nodes, or storage moved to ClickHouse/VictoriaMetrics.

**Decisions**

- Domain: `app.aivapour.com` (dashboard, signup) and `ingest.aivapour.com` (agents + OTLP on 443). DNS A records point both at the monitoring VPS, kept separate from the aivapour.com WordPress server
- Uptime-check public status pages: `status.aivapour.com`, or a customer's own domain via CNAME
- Name: Ulmetry (renamed from PulseWatch on 2026-12-04). Go module `github.com/praveshphp/ulmetry`; binaries `ulm-agent` and `ulm-server`
- PromQL subset (2026-12-04): queries run on the upstream `prometheus/promql` engine (same repo as the TSDB library) over an org-scoped queryable. An AST check allows only the supported subset (`rate`, `sum by`, `avg`, `max`, `quantile` and plain selectors), with a query timeout and a series/point limit. This replaces writing our own parser
- Wire encoding (2026-12-04): Protobuf code is generated with `protoc-gen-go` plus `vtprotobuf` (reflection-free Marshal/Unmarshal and object pools) to meet the no-reflection-on-hot-paths rule. Generated code is committed, so building needs no `protoc`
- TSDB per org (2026-12-04): one Prometheus TSDB instance per org, opened on first use and closed after it has been idle for a while. Each open instance costs a few MB (head block, WAL, compaction). That is fine up to tens of active orgs; at hundreds, revisit (a shared TSDB with an `org_id` label, or the milestone-13 scale-out)
- Deferred from milestone 1 (2026-12-04): the agent's disk spill buffer moves to milestone 2 (M1 keeps a small in-memory retry buffer); config push via heartbeat, `install.sh`/systemd, and TLS/autocert move to milestone 6
- Key hashing (2026-12-04): API keys are 256-bit random values stored as SHA-256 hashes, so lookup stays a fast in-memory map hit; user passwords use bcrypt
- Metrics ingest path (2026-12-04, milestone 1): metric samples are appended to the org's TSDB inside the request, one transaction per agent batch. The TSDB head block already is the in-memory buffer and its WAL the crash safety, so metrics skip the separate ring buffer from "Ingest path" step 2 (this is how Prometheus remote-write works too). Measured: ~53 µs per 100-sample batch on one connection (~1.9M samples/s). The ring buffers and writer goroutines remain the plan for logs and traces (milestones 2 and 5)
- Host identity (2026-12-04): hosts are keyed by (org_id, /etc/machine-id); the hostname is only a display name. Series carry server-set `host` and `host_id` labels; agents cannot set reserved labels. Hosts' last-seen times and latest headline values live in memory and are flushed to SQLite every 10 s
- Users (2026-12-04, milestone 1): a user belongs to exactly one org (users.org_id). Milestone 7 moves this to a memberships table for invites and multiple orgs per user
- Agent filesystems (2026-12-04): read-only mounts are skipped (they always look 100% full), as are network filesystems (statfs on a dead mount can hang)
- Free trial: 30 days after public launch; plans, limits and pricing managed from the super-admin backend
- Live tail transport (2026-12-05, milestone 2): Server-Sent Events instead of WebSocket. Tail is one-way (server → browser); SSE needs only the standard library, works over HTTP/2 and reconnects by itself
- Log file tailing (2026-12-05, milestone 2): the agent polls each file's size and inode every second instead of using fsnotify. Rotation (rename or copy-truncate) is detected reliably, it works on network filesystems where inotify does not, and it adds no dependency (Filebeat and Promtail work the same way)
- Log text search (2026-12-05, milestone 2): search terms match whole words (case-insensitive for ASCII), and "quoted phrases" match exact text. Per-block bloom filters hold whole tokens, so substring search would have to decompress every block and could not meet the 1 s target (Loki and VictoriaLogs behave the same)
- Log store layout (2026-12-05, milestone 2): a stream is one label set {host_id, host, service, source, level}. Each org has an in-memory head (searchable at once, bounded at 32 MB) protected by a WAL; every 5 min, or when the head is full, it is sealed into ≤1 MB zstd blocks, each with a token bloom filter, appended to hourly segment files and indexed in a per-org Pebble DB by (min time, stream). Blocks never span an hour bucket, so a time-range scan only needs to look 1 h before its start
- Agent buffering (2026-12-05, milestone 2): batches queue in memory (4 MB); past that, or as soon as a send fails, new batches go to the on-disk spill queue (200 MB, oldest dropped) and are replayed first, in order. Writing to disk during an outage means a hard kill can't lose lines whose log positions were already saved. Log positions are saved every 5 s and on shutdown
- Pebble version (2026-12-05): `github.com/cockroachdb/pebble/v2` (v1 is in maintenance); same library as named in the stack
- Notification secrets (2026-12-05, milestone 3): channel settings that must be read back to send (Telegram bot tokens, Slack/Discord/webhook URLs, webhook signing secrets) are encrypted in SQLite with AES-256-GCM, not hashed. The key comes from `ULM_SECRET_KEY` (base64, 32 bytes) or, if unset, a key file created once at `<data>/secret.key` (mode 0600). SMTP credentials are server settings (`ULM_SMTP_HOST/PORT/USER/PASS/FROM`); an org's email channel stores only recipients
- Uptime results (2026-12-05, milestone 3): every check result is written to the org's TSDB as `uptime_up`, `uptime_response_seconds` and `uptime_tls_days_left` (labels `check_id`, `check`), so charts reuse the metrics query path; incidents (down → up) live in SQLite. A check is down after N consecutive failures (default 2). HTTP checks use fresh connections (no keep-alive) so response times include connect + TLS
- Ping checks (2026-12-05, milestone 3): ICMP uses Linux unprivileged ping sockets when `net.ipv4.ping_group_range` allows, else raw sockets (needs `CAP_NET_RAW`, granted by the M6 systemd unit / Docker setup). Without either, ping checks fail with a message suggesting a TCP check
- Check targets (2026-12-05, milestone 3): private and loopback targets are allowed by default (self-hosted users monitor 127.0.0.1:3306 etc.). `-checks-block-private` refuses private, loopback, link-local and cloud-metadata addresses at dial time; it becomes mandatory in the SaaS phase (M7)
- Alert rules (2026-12-05, milestone 3): kinds metric (a builder that produces a PromQL-subset instant query, evaluated per series), host_down, log (match counters kept at ingest, 10 s buckets), uptime and tls. Every rule is evaluated every 30 s; each (rule, instance) moves pending → firing → resolved, with optional reminders; state is saved in SQLite so restarts don't re-notify. Silences mute notifications per rule or per host. New orgs get default rules (host down, high CPU, memory, disk, uptime down, TLS expiring). APM and container rules arrive with M5/M4; domain-name (WHOIS) expiry and agent-side local checks are deferred (M4+)
- Access-log APM (2026-12-05, milestone 4): the agent turns every access-log line (any entry carrying method/path/status fields, from files or containers) into cumulative counters per service, method and normalised route, shipped every 10 s: `http_server_requests_total{status_class}` and a classic histogram `http_server_request_duration_seconds_bucket/_sum/_count` with 12 fixed buckets (5 ms … 10 s, +Inf). All carry `source="access_log"`; OTLP traces (M5) will write the same names with `source="trace"`, so APM pages and rules serve both. Native histograms are a later optimisation
- Route normalisation (2026-12-05, milestone 4): query strings dropped; numeric, UUID, ≥16-char hex, date and long token segments become `:id`, `:uuid`, `:hash`, `:date`, `:token`; static files (css, js, images, fonts…) are one `(static)` route; custom `apm.routes` patterns (`/product/*` → `/product/:slug`) win; at most 300 routes per service (the rest are `(other)`); routes idle for an hour stop being sent
- Docker metrics (2026-12-05, milestone 4): the agent uses the Engine API's one-shot stats (no 1–2 s sampling wait per container) and computes CPU % from the change since its previous reading; memory excludes reclaimable page cache, like `docker stats`. Series are labelled by container name and compose service, not ID, so redeploys keep their history. Snapshots (state, health, image, restarts) travel with each metrics batch for the host page
- APM and container alert rules (2026-12-05, milestone 4): added now (not M5) since access-log data exists. Rule kinds are validated in Go; migration 3 rebuilds `alert_rules` without the SQL CHECK on kind so future kinds need no rebuild. Default rules are versioned per org (`defaults_seeded` holds the version), so new defaults reach existing orgs once
- Agent local checks (2026-12-05, milestone 4): TCP/HTTP probes from the host (`checks:` in agent.yaml) run on their own goroutine; results go out as `agent_check_up` / `agent_check_response_seconds` and in the batch snapshot for the host page; alert with a metric rule. Not merged into the Uptime page yet
- OTLP receiver (2026-12-05, milestone 5): gRPC (`grpc-go`, the one new direct dependency) on :4317 and OTLP/HTTP (protobuf and JSON) on :4318, both also served on the main port (`/v1/traces`, and gRPC by content type) so one `ingest.` address on 443 handles agents and apps. OTLP message types are generated from the OpenTelemetry trace protos with vtprotobuf (no reflection; a vtproto gRPC codec replaces the default); compatibility is tested with the official OpenTelemetry Go SDK exporters. Apps authenticate with an ingest key in `authorization: Bearer …`
- Trace request metrics (2026-12-05, milestone 5): every span is seen before sampling; SERVER and root spans update per-org counters (route from `http.route`, else the normalised URL path, else the span name; a span with status ERROR and no HTTP status counts as 5xx) flushed to the TSDB every 10 s with `source="trace"`. APM pages list each (service, source) separately; APM rules can filter by source
- Trace sampling (2026-12-05, milestone 5): tail-based. Spans wait in memory until 10 s after a trace's last span (capped at 64 MB per org, oldest decided first), then the whole trace is kept if it has an error, if its root is slower than its route's p95 (from the request histogram) or ≥ 1 s when unknown, or at random with the configured rate (default 10%). Decisions are remembered for 10 minutes so late spans follow their trace
- Trace store (2026-12-05, milestone 5): `<data>/orgs/<id>/traces/`, same design as the log store (WAL-protected head, zstd blocks in hourly segments, Pebble index). Index keys: trace ID → blocks (lookup), and a per-trace summary keyed by start time (search by service, route, errors, minimum duration). Retention 3 days
- Logs ↔ traces (2026-12-05, milestone 5): no extra index — a trace ID is one token in the log blooms, so "logs of this trace" is a text search; log entries with a `trace_id` field link to the trace
- New counter series start at 0 (2026-12-05, milestone 5): the APM aggregator (agent access logs and server traces alike) sends a brand-new series as 0 on its first flush and the real count from the next one. Without this, `rate()` never sees the first increase of a series, so the first error on a quiet endpoint was invisible. Cost: a new series shows up one flush (10 s) later
- Trace routes and downstream search (2026-12-05, milestone 5): when a request span has no `http.route`, the pipeline adds the normalised route as `ulm.route`, so trace search by route matches the APM endpoint list. Each trace summary also lists the (service, route) of every request span in it (up to 16), so a downstream service's APM page (e.g. payments → `POST /charge`) finds traces that started in another service. The list is appended to the summary encoding; older summaries decode with an empty list
- Rollups (2026-12-05, milestone 6): per-org TSDBs `tsdb-1m` and `tsdb-1h`, filled by an hourly job from raw data older than 2 h 10 min (the late-arrival window), in 6 h steps with a saved watermark (`<org>/rollup.json`). Counters (`_total`, `_bucket`, `_sum`, `_count`) keep the bucket's last value; gauges keep the average (no max: spikes are smoothed beyond 6 h, accepted to halve rollup storage). Samples are stamped at bucket end. Queries pick raw ≤ 6 h, 1 m ≤ 7 d, 1 h beyond (or coarser when the range starts before a retention); rollups before the watermark and raw after it are merged, split on a step boundary with select hints clamped per side, and the step is at least two buckets, so no `rate()` window mixes resolutions
- Backups (2026-12-05, milestone 6): taken inside the running server (stores hold file locks): TSDB snapshots, Pebble checkpoints plus hard-linked segments and copied WALs, SQLite `VACUUM INTO`, staged inside the data folder and packed into one `.tar.zst` with a manifest and the secret key. Off-site copies are left to rclone/rsync for now (S3 upload considered for M7/M9)
- Server admin (2026-12-05, milestone 6): until M7 adds a super-admin, the owner of the first organisation manages server-wide things (backups, profiling, the Server page). Replaced by the super-admin flag in M7
- TLS (2026-12-05, milestone 6): built-in autocert (`-tls-domains`, cache in `<data>/certs`) or certificate files reloaded on renewal; port 80 serves ACME challenges and redirects; with TLS the OTLP ports are TLS too and gRPC keeps working on 443 over HTTP/2
- Agent installer (2026-12-05, milestone 6): release builds embed both Linux agents (build tag `agentdist`); `/install.sh` downloads from the server itself, so nothing else needs hosting. The agent runs as user `ulmetry` with adm/systemd-journal/docker groups when present, under a hardened unit
- Remote agent config (2026-12-05, milestone 6): org-wide and per-host YAML in SQLite, validated with the agent's own rules; only interval, process_interval, top_processes, logs, apm and checks may be set (never server, key or paths). The version (FNV hash) rides on every metrics response; agents fetch on change and restart their collectors in-process (not the process), and report the applied version
- Custom dashboards (2026-12-05, milestone 6): JSON layouts in SQLite (the export format), panels timeseries/stat/logs/uptime on a 12-column grid, `$host`/`$window` placeholders, every query validated against the PromQL subset on save. Instead of seeding a default dashboard into every org, the empty state offers a one-click "Server overview" template (no surprise re-creation after deleting it)
- Windows dev note (2026-12-05, milestone 6): Prometheus preallocates 128 MB head-chunk files per open TSDB on Windows only (a few KB on Linux), so dev data folders look large there
- Accounts (2026-12-05, milestone 7): a login can belong to several orgs through a `memberships` table (role per org); migration 6 moved `users.org_id/role` there and made the owners of the first org super-admins (a `users.super_admin` flag replaces "owner of org 1" for backups, the Server page and the new Admin backend). Sessions remember the open org; role, membership, 2FA and suspension are looked up with the (1-minute cached) session, and the cache is cleared on every change so they apply on the next request
- Sign-up and links (2026-12-05, milestone 7): `-signup off|invite|open` (default off, open with `-saas`). With SMTP, open sign-up requires email confirmation; without SMTP nobody can confirm, so it's skipped, invite links go to the inviter and super-admins make reset links. Verification, reset and invite tokens are random, stored as SHA-256, single-use, and travel in the URL fragment (never sent to servers or in Referer). Login, sign-up and email requests are rate-limited per IP and per account (in-memory token buckets; `-trust-proxy` takes the IP from X-Forwarded-For)
- Two-factor login (2026-12-05, milestone 7): TOTP (RFC 6238) implemented with the standard library; secrets encrypted with the server's secret key; a used time step can't be replayed; 10 one-time recovery codes (SHA-256). A password login with 2FA returns a 5-minute, 5-try ticket for the code step. QR codes come from `github.com/skip2/go-qrcode` (MIT, no dependencies). Owners can require 2FA for their org
- Plans and quotas (2026-12-05, milestone 7): plans live in SQLite and hold limits only (hosts, samples/s, log bytes/day, spans/day, checks, minimum check interval, trial days; 0 = unlimited); orgs without a plan use the default plan, and with no plans nothing is limited. Prices and Stripe are milestone 8; plan-based retention is milestone 9. Limits are checked in memory at ingest (~0.2 µs per request; samples use a 60-second token bucket, logs and spans count per UTC day) and usage is flushed to `org_usage` every minute. Over-limit data is dropped: `429` + `Ulm-Drop: 1`, which agents treat as "drop, don't retry" (OTLP gets a partial-success reply); suspended orgs and ended trials get `403`. A trial only applies while the org is on a plan with trial days, so moving it to another plan lifts it. New-host checks are serialised with the insert so simultaneous hosts can't exceed the limit
- Suspension (2026-12-05, milestone 7): a suspended org can still sign in and read, but ingest is refused, settings are read-only, and its uptime checks and alert rules are not loaded (no probes, no notifications). Deleting an org (super-admin, slug confirmation) deletes its rows by ON DELETE CASCADE, closes its open stores and removes `<data>/orgs/<id>`
- Domains (2026-12-05, milestone 7): with `-app-domain` and `-ingest-domain`, the app name serves only the dashboard and API and the ingest name only `/ingest/`, `/v1/traces`, the installer and health; any other name (IP, localhost) serves everything so a DNS mistake can't lock the operator out. Both names get autocert certificates unless TLS is configured explicitly; the installer and Setup page use the ingest name. `-saas` also forces `-checks-block-private` (decided in M3) and a 30 s minimum check interval
- OTLP logs (2026-12-05, milestone 8): `/v1/logs` over HTTP (protobuf, JSON) and the gRPC LogsService, generated with vtprotobuf like traces (protoc 3.13 with the local plugins; generated code committed). A record becomes a log line: service.name and host.name from the resource, level from the severity number (else text), attributes as fields, the trace ID as a `trace_id` field. Plan log limits apply; over the limit the exporter gets a partial-success reply
- WordPress plugin (2026-12-05, milestone 8): `wordpress/ulmetry`, PHP 7.4+, no extension. One SERVER span per request (method, path, status, duration, DB query count; REST/AJAX/cron/admin get fixed route names, other paths are normalised by the server) and PHP errors as OTLP log records with the request's trace ID. Requests append a JSON line to a spool file in uploads (file lock); about every 10 s (or at 256 KB) one request renames the spool and sends it as one OTLP/JSON traces export plus one logs export, after `fastcgi_finish_request()` where available. Send timeout 3 s; on failure a 60 s backoff, at most 5 unsent batches and a 4 MB spool cap, so a dead server never slows the site. Refusals that won't change (Ulm-Drop, 400/401/403/413) count as delivered. The server embeds the plugin and serves it as `/download/ulmetry-wordpress.zip`. Browser page-load timings (RUM) are deferred
- Billing (2026-12-05, milestone 8): plan prices in cents (monthly fee; per host, per GB of logs and per million spans above included amounts; a currency per plan). A small hand-written Stripe client (form posts, pinned API version 2024-06-20) instead of stripe-go. Ulmetry creates the Stripe product, prices and three meters (hosts: last value; log MiB and thousand spans: sums) from the plan amounts, only re-creating prices whose amounts changed. Owners buy through Checkout; signed, idempotent webhooks link the subscription and switch the plan; the customer portal handles cards, invoices and cancelling (back to the default plan). Daily after midnight UTC each subscribed org's usage goes to the meters once per day (3-day catch-up). Failed payment: warning, 7-day grace, then suspension with a billing reason that a later payment lifts. Secrets come from the environment only. `tools/stripefake` stands in for Stripe locally
- Status pages on their own names (2026-12-05, milestone 8): `-status-domain` serves `/<slug>`; an org's own domain is verified by a CNAME to that name or a TXT record `_ulmetry.<domain>` with an org-specific token, and then served with only its status page (the dashboard bundle marked with the slug, its assets and its public API: no session cookie ever reaches a customer-controlled name). Autocert issues certificates for verified domains only
- Onboarding (2026-12-05, milestone 8): a Welcome page after sign-up (servers, apps, WordPress, website) creates an ingest key and watches for the first data. An org without hosts lands on Uptime (only checks) or APM (only services). SaaS servers start with editable Free (default) and Paid plans
- Plan-based retention (2026-12-05, milestone 9): plans hold metric, log and trace days (0 = the server maximum); the effective value is the smaller of plan and server flag. Metric days cap raw data and both rollups. Open TSDBs get a changed retention within a minute through `ApplyConfig` (no restart); log and trace stores apply theirs hourly per open store, right after opening, and once a day to orgs whose store isn't open, so an org that stopped sending is still cleaned up
- Log scrubbing (2026-12-05, milestone 9): per-org flags (emails, IPs, tokens and keys, card numbers with the Luhn check) applied by hand-written single-pass scanners (no regexp) in the log and trace stores' BeforeAppend hooks, so agent logs, OTLP logs and span attributes are all covered before storage, tail and alert counting. Trace and span IDs, routes and span names are never touched; hex strings count as secrets from 40 characters, so 32-character trace IDs stay. About 0.45 µs per line with everything on, no allocation for clean lines. Off by default; SaaS servers default new orgs to emails + tokens (a settings row the super-admin can change)
- Free → trial (2026-12-05, milestone 9): a deliberate super-admin action, not automatic. It sets the plan's trial days for new orgs and gives existing orgs on it (no trial, no subscription) a trial ending after a notice period; an offer text is shown in the banner and emails. Reminder emails go to owners 30/7/1 days before the end, once each per trial end (stored on the org), skipping the 30-day one for orgs younger than two days
- Legal documents (2026-12-05, milestone 9): privacy policy, terms and DPA stored as versioned Markdown in SQLite, rendered by a small element-building Markdown component (no innerHTML). Starter templates are plain-English drafts with a marker line that blocks publishing until removed. Published terms make acceptance mandatory at sign-up and invite sign-up (version + time per user); new versions don't force re-acceptance. Users can delete their account (sole-member orgs go with it) and owners their org, both refused while a Stripe subscription is active
- Uptime regions (2026-12-05, milestone 9): remote probes are `ulm-server probe` (no new binary; same Prober) authenticated by `ulmp_` tokens (SHA-256 in SQLite). They pull the check list every 30 s (only what running a check needs, no org data) and push results every 5 s; nothing is stored on the probe. The main server keeps the latest result per region in memory and decides on its own schedule: failing when ≥ 2 fresh regions fail, or all of them when fewer than 2 are fresh (fresh = within 3 intervals + 30 s). Per-region results go to `uptime_region_up` / `uptime_region_response_seconds{region}`; the combined result keeps the existing series, so charts and alert rules are unchanged
- Encryption at rest (2026-12-05, milestone 9): left to the disk (cloud volume encryption or LUKS), documented in operations.md; Ulmetry already encrypts stored secrets and hashes passwords and keys
- Sessions without an org (2026-12-06, after milestone 9): `sessions.org_id` has no foreign key any more (migration 9; 0 = no org). Removing a member, leaving, or deleting an org moves the affected sessions to another org of the same user (oldest membership) or to none, instead of deleting them; access to the old org ends either way because roles are looked up per request. Before this, a user with no org got a 500 at login
- Public website (2026-12-06, after milestone 9): the marketing pages (home, pricing, five product pages, self-hosted, integrations) are served by `ulm-server` itself from `internal/site`: Go `html/template` files and plain CSS embedded with `go:embed`, no JavaScript framework and no build step. They are on by default in SaaS mode (`-site on|off`). A signed-out visitor at `/` gets the home page; a valid session cookie gets the dashboard, so app URLs don't change. Pages are rendered per request (about 40 µs) so the header can show the signed-in state and the pricing page can read the live plans (cached 30 s). They can move to a separate marketing host later without touching the app
- Hosted trial and free customers (2026-12-06, before milestone 10): at launch the Free plan becomes a **60-day** trial (Admin → Plans → "Make it a trial…", 60 days). To make one customer free, the super-admin puts their organisation on a plan without a price and without trial days (e.g. "Complimentary"); no extra code is needed, since a trial applies only while an org is on a plan that has one
- Self-hosted licences (2026-12-06, milestone 10): the repository stays private and there is no source release. A licence key is an Ed25519-signed text (`ULM1.<payload>.<signature>`: licence ID, customer, email, hosts, kind, issue and expiry times) checked offline against a public key built into release binaries (`make release` reads `deploy/license.pub`; other builds trust a development key, so development keys never work on releases). Only app.aivapour.com holds the private key (`ULM_LICENSE_SIGNING_KEY`); SaaS mode refuses to start without the matching key, so a self-hosted copy can't escape its licence with `-saas`. Keys aren't stored: they are re-signed from the licence row (Ed25519 is deterministic; the row's updated time is the issue time). One licence covers one server and counts the hosts of every org on it; when over the limit, the oldest hosts up to the limit are accepted (registry check per batch: two atomic loads, about 1 ns) and the rest get 429 + `Ulm-Drop`. A new server works with 1 host for 14 days without a key; keys warn 14 days before expiry and keep working 14 days after; revoked keys stop at the next check-in; nothing is ever deleted. Daily check-in (POST /api/v1/license/checkin: random install ID, licence ID, version, OS, host and org counts; never host names or data) records installs and returns renewed keys: free keys last 35 days and renew below 21 days left while free keys are offered (so switching free keys off ends free use within about 7 weeks), paid keys follow the Stripe period (+3 days). Each org has one licence that moves free → paid (Stripe subscription with a host quantity, metadata kind=license so its events never touch the hosted plan) → free again when cancelled, keeping its ID so servers pick up changes without re-pasting the key. A deliberately small threat model: a determined person can patch a binary; the private repository, signed keys and the terms are what stop businesses
- User manual (2026-12-06, after milestone 10): an illustrated manual is served by the server at `/docs` from Markdown pages and JPEG screenshots embedded in `internal/manual` (about 2 MB), rendered at start-up by a small built-in Markdown renderer (headings, lists, labelled code blocks, notes, tables, images, links; everything escaped), so there is no new dependency. It is readable only by signed-in super-admins until the `docs_public` setting is switched on under Admin → Launch. Screenshots come from a demo setup (two servers, agents, the trace generator, the fake Stripe) and are refreshed by hand when screens change
- Removing hosts (2026-12-06): owners and admins can remove a host (DELETE /api/v1/hosts/{id}); its row goes and the registry forgets it, which frees its place in plan and licence host counts; stored data stays until retention; a still-running agent comes back as a new host
- Windows server builds (2026-12-06): `make release-windows` builds `ulm-server-windows-amd64.exe` with the Linux agents embedded (so a Windows server can hand out install.sh) and the licence public key. The agent stays Linux-only; the manual explains Task Scheduler for start-up and machine environment variables for settings
- Target customers (2026-12-07, milestone 11): first focus on agencies and freelancers who host clients' WordPress/PHP sites on their own servers (3–50 servers, Nginx/Apache/OpenLiteSpeed). Nothing is removed for this: the focus only changes what the website puts forward, set in Admin → Website, and can be switched back without code changes
- Public demo (2026-12-07, milestone 11): `/demo` signs visitors in for 2 hours as a shared viewer login (`demo@ulmetry.invalid`, a reserved domain nobody can sign up or be invited with) of an organisation the super-admin picks. Demo sessions may only use GET, and not the members, invites, alert channels, keys, billing or account endpoints. The demo shows real data from a server the owner connects to that organisation; there is no fake data generator
- Sign-up sources (2026-12-07, milestone 11): the website stores the `ref`/`utm_source` of a visitor's link in a first-party cookie (`ulm_src`, 30 days, HttpOnly); sign-up records it on the organisation (`direct` if none). Organisations created in the dashboard have no source and are counted apart in Admin → Growth, so an agency making one organisation per client doesn't inflate sign-ups. No third-party analytics
- Onboarding emails (2026-12-07, milestone 11): off by default (Admin → Launch), because they write to customers. When on: a day and four days after sign-up, to owners of sign-ups with no host and no uptime check, never to organisations older than 8 days
- Comparison pages (2026-12-07, milestone 11): off by default; claims about other products stay general (no prices) and each page says when it was checked, that products change, and that the other product is the better choice in named cases
