# Ulmetry

A fast, self-hosted monitoring platform: host and container metrics, logs, APM from access logs and OpenTelemetry traces, uptime checks, alerts and custom dashboards. Two static Go binaries, with no external database. Install and operations: [`docs/install.md`](docs/install.md), [`docs/operations.md`](docs/operations.md); measured performance: [`docs/BENCHMARKS.md`](docs/BENCHMARKS.md); API: [`docs/api.md`](docs/api.md). The design lives in [`docs/PLAN.md`](docs/PLAN.md) and the progress log in [`docs/CHANGELOG.md`](docs/CHANGELOG.md).

## Quick start (local development on Windows + WSL2)

You need Go, GNU make, Node.js (for the dashboard) and WSL2 Ubuntu (the agent reads Linux `/proc`). The commands below work in PowerShell; run them one per line (Windows PowerShell 5.1 has no `&&`).

```powershell
make web            # build the dashboard (web/dist, embedded in the server)
make build          # bin/ulm-server.exe + bin/ulm-agent-linux-amd64

# First run only: create your org, a login and an ingest key
.\bin\ulm-server.exe init -data ./data -email you@example.com

make run-server     # dashboard + API + ingest on http://localhost:8080
```

Copy `deploy/dev/agent.yaml` to `deploy/dev/agent.local.yaml` (git-ignored) and paste the ingest key into `api_key`. Then, in a second terminal:

```bash
make run-agent      # builds the Linux agent and runs it inside WSL
```

Open http://localhost:8080 and sign in. The host appears within about 10 seconds.

The run script finds the server automatically: `127.0.0.1:8080` with WSL mirrored networking, or the Windows host's gateway IP with NAT networking. If it can't connect, allow inbound port 8080 in Windows Firewall or set `ULM_SERVER`.

For hot-reload dashboard work, run `cd web; npm run dev` (PowerShell 5.1 has no `&&`). That serves on :5173 and proxies `/api` to :8080.

### Logs

The dev agent config ships four log sources: three demo logs in `/tmp/ulmetry-demo` and `/var/log/syslog`. To fill the demo logs, run this in WSL while the agent runs:

```bash
./deploy/dev/demo-logs.sh        # writes access, PHP error and JSON app logs; Ctrl+C to stop
```

Then open **Logs** in the dashboard. Search matches whole words (`timeout`), and quotes match exact text (`"Fatal error"`). **Go live** streams new lines as they arrive.

To ship your own logs, add entries under `logs.files` in the agent config:

```yaml
logs:
  files:
    - path: /var/log/nginx/access.log     # globs work too: /usr/local/lsws/logs/*.log
      service: nginx
      parser: access                      # auto (default) | access | php | json | plain
    - path: /var/log/php_errors.log
      parser: php                         # joins stack traces into one entry
  docker:
    enabled: true                         # default: on when /var/run/docker.sock exists
```

The agent keeps read positions and its offline buffer in `state_dir` (default `/var/lib/ulmetry-agent`). Files that already exist when the agent starts are tailed from the end; files that appear later are read from the start.

### APM from access logs, containers and local checks

**APM** needs no code changes in your apps. Every access-log line the agent ships with `parser: access` (Nginx, Apache and OpenLiteSpeed: the combined format, plus Apache's common and vhost_combined) also becomes request metrics per service and route: requests per minute, 5xx and 4xx rates, and p50/p95/p99 latency. For latency, add the request time at the end of the log format: `$request_time` in Nginx's `log_format`, `%D` (microseconds) in Apache's `LogFormat` or OpenLiteSpeed's log format. The **APM** page lists services, then endpoints sorted by total time spent, then charts per endpoint. URLs are grouped automatically (`/post/123` → `/post/:id`, static files → `(static)`). You can add your own patterns:

```yaml
apm:
  routes:
    - match: /product/*        # * = one path segment, /** = the rest
      name: /product/:slug
  ignore: [/health, /wp-admin/**]
  static_assets: group         # or ignore
```

**Containers.** When the agent can reach `/var/run/docker.sock`, the host page shows every container (state, health, CPU, memory, restarts) with CPU and memory charts. In WSL this needs Docker Desktop's "WSL integration" switched on for your distro.

**Local checks** run on the agent's own host, for services the server can't reach:

```yaml
checks:
  - name: mysql
    type: tcp
    target: 127.0.0.1:3306
  - name: app-health
    type: http
    target: http://127.0.0.1:8000/health
    keyword: ok
```

The host page shows the results. To alert on them, add a metric rule on **Local check up (1 = up)** `< 1`. Two more default rules are added to every organisation: **Container restarting** (more than 3 restarts in 10 min) and **High error rate** (more than 5% 5xx for 5 min, ignoring services below 0.1 req/s).

### Traces (OpenTelemetry)

Apps instrumented with OpenTelemetry send traces straight to the server: OTLP/gRPC on port **4317**, OTLP/HTTP on **4318** (`POST /v1/traces`, protobuf or JSON), and both on the main port too. Authenticate with an ingest key: `authorization: Bearer ulm_...`. The **Setup** page in the dashboard has copy-paste instructions for PHP/CakePHP, WordPress and Python; [docs/traces.md](docs/traces.md) has the details.

- **APM** counts every request from every trace (rate, errors, p50/p95/p99), listed per service with a *Traces* badge. Access-log numbers stay separate (*Access log* badge), so a request is never counted twice.
- **Sampling:** the server waits until a trace is complete (10 s with no new spans), then keeps every trace with an error, every trace slower than its route's usual p95 (or ≥ 1 s), and 10% of the rest (`-trace-sample-rate`). Kept traces stay for 3 days (`-trace-retention`).
- **Traces** appear under each APM service and endpoint (filter errors only, sort slowest first). A trace opens as a waterfall: spans in call order, the span with the most time of its own highlighted, attributes and exceptions on click.
- **Logs ↔ traces:** "View logs" on a trace searches logs for its trace ID; a log line with a `trace_id` field gets a "View trace" button.

Try it without an app — this sends demo traces with the official OpenTelemetry SDK:

```bash
make tracegen KEY=ulm_...      # 20 req/s for 1 minute to localhost:4318
```

### Uptime checks and alerts

**Uptime** checks websites (HTTP/HTTPS: status code, response time, optional "must contain" text, certificate expiry), ports (TCP) and hosts (ping) every 30 s to 5 min. A check counts as down after 2 failures in a row (configurable). Use **Test** in the editor to try a check before saving. Ticking "public" puts a check on the read-only status page at `/status/<org-slug>`; enable that page at the bottom of the Uptime page.

**Alerts** evaluates every rule every 30 s. New organisations start with six rules: host down, high CPU, memory, disk, uptime check down, and TLS expiring within 14 days. Rules only record history until you attach a channel: add one under **Alerts → Channels**, press **Send test**, then tick it in each rule. Silences mute notifications during maintenance.

| Channel | What you need |
|---|---|
| Telegram | a bot token from @BotFather and the chat ID (add the bot to the chat) |
| Slack / Discord | an incoming-webhook URL |
| Webhook | any URL; requests are signed with `X-Ulmetry-Signature: sha256=HMAC(secret, body)` |
| Email | the server's SMTP settings (below), then recipient addresses per channel |

Server settings for alerts:

```bash
ULM_SMTP_HOST=smtp.example.com ULM_SMTP_PORT=587 ULM_SMTP_USER=… ULM_SMTP_PASS=… ULM_SMTP_FROM=alerts@example.com \
  ./bin/ulm-server serve -data ./data -public-url https://monitor.example.com
```

Channel secrets (bot tokens, webhook URLs) are encrypted with `ULM_SECRET_KEY`, or with `<data>/secret.key`, which is created on first start. Back that file up with the data folder: without it, saved channels can't be decrypted. Ping checks need unprivileged ICMP (`net.ipv4.ping_group_range`, on by default in Ubuntu) or `CAP_NET_RAW`. For a shared or SaaS server, start with `-checks-block-private` so checks can't probe internal addresses.

### Dashboards, long-term history and agent config

- **Dashboards:** build your own from any metric (a query builder, or PromQL), log filter or uptime check: charts, single numbers, log histograms and check lists on a 12-column grid. One time range and host filter apply to every panel. Drag panels or use the buttons to arrange them. Export a dashboard as JSON and import it on another server. “Create Server overview” gives you a ready-made one.
- **Long-term history:** metrics are kept raw for 15 days, then as 1-minute averages for 90 days and 1-hour averages for a year (`-retention`, `-retention-1m`, `-retention-1h`). Charts pick the right resolution automatically, so a 90-day chart loads as fast as a 1-hour one. Host and uptime pages offer 30d and 90d ranges.
- **Agent config from the dashboard:** under **Setup → Server agent** (all hosts) or at the bottom of a host page (that host only), write YAML for log files, checks, APM routes and intervals. Agents pick it up within about 10 seconds and restart their collectors without restarting the process. The server URL, key and local paths can never be set this way.

### WordPress, websites, status pages and billing

- **Welcome page:** after sign-up, pick servers, apps, a WordPress site or just a website, and follow three steps (the ingest key is made for you; the page notices when data arrives).
- **WordPress plugin:** download it from your server (`/download/ulmetry-wordpress.zip`, also linked on the Welcome and Setup pages). It sends page timings and PHP errors from any host, shared hosting included, batched in the background. `make wp-test KEY=ulm_...` checks it against a running server.
- **OpenTelemetry logs:** apps can send logs to `/v1/logs` as well as traces.
- **Status pages on your own name:** `-status-domain status.example.com` serves every public status page at `/<org>`, and an organisation can put its page on its own domain (CNAME + Verify under Uptime).
- **Billing:** plans can have prices (monthly fee, per host, per GB of logs, per million spans); owners buy them with Stripe Checkout under **Settings → Billing**, usage is reported to Stripe daily, failed payments get a 7-day grace period. Set `ULM_STRIPE_SECRET_KEY` and `ULM_STRIPE_WEBHOOK_SECRET`; `make stripefake` stands in for Stripe locally. See [docs/operations.md](docs/operations.md#billing-stripe).

### Public website

- **Marketing pages in the server:** with `-saas` (or `-site on`), signed-out visitors at `/` get a home page instead of the sign-in form. The other pages are `/pricing`, `/product/infrastructure`, `/product/logs`, `/product/apm`, `/product/uptime`, `/product/alerts`, `/self-hosted` and `/integrations`, plus `/robots.txt` and `/sitemap.xml`. Signed-in users still get the dashboard at `/`. The pricing page reads the plans from **Admin → Plans**, so a price change shows within 30 seconds, without a release. The templates and styles are in `internal/site` (plain HTML templates and CSS, no build step). `-site off` turns the pages off.

### User manual

- **At `/docs` on the server:** an illustrated manual (19 pages, screenshots) for super-admins, hosted and self-hosted customers and team members, with every command for Linux and Windows. Only super-admins can read it until **Admin → Launch → Public manual** is ticked. Pages are Markdown in `internal/manual/pages`, screenshots in `internal/manual/img`.
- **Windows server:** `make release-windows` builds `dist/ulm-server-windows-amd64.exe` with the Linux agents built in; see the manual's "Install the server on Windows".
- **Remove host:** at the bottom of a host's page (owners and admins), for machines that are gone for good.

### Self-hosted licences

- **Licence keys:** a self-hosted server needs a key from app.aivapour.com (**Settings → Self-hosted**): free for 1 host, or paid per extra host monthly or yearly. Paste it under **Admin → Licence**. Without a key a new server accepts 1 host for 14 days. Keys are signed and checked offline; a daily check-in brings renewals and host changes, and lets app.aivapour.com see which servers run Ulmetry (no host names or data are sent).
- **On app.aivapour.com:** **Admin → Self-hosted** sets the offer (free keys on or off, prices), issues keys by hand, withdraws them, and lists every licence and server. The server needs `ULM_LICENSE_SIGNING_KEY` (from `ulm-server license keygen`), and `make release` builds the matching public key from `deploy/license.pub` into the binaries. Details: [operations.md](docs/operations.md#self-hosted-licences).
- **Local development:** builds without a release key trust a development key. `-saas` then signs with it automatically, and the self-hosted server's check-in goes to `-license-server` (for example `http://127.0.0.1:8080`).

### Public launch: trials, retention, privacy, regions

- **Trials:** **Admin → Plans → Make it a trial…** turns the Free plan into a trial (30 days for new sign-ups, a notice period for existing users, an optional upgrade offer). A banner counts down and owners get reminder emails 30, 7 and 1 days before the end.
- **Retention by plan:** each plan sets how many days metrics, logs and traces are kept (up to the server's own limits); **Settings → Organisation** shows it.
- **Log scrubbing:** owners can have email addresses, IP addresses, tokens and keys, and card numbers removed from logs and traces before they are stored.
- **Legal pages:** privacy policy, terms and DPA edited under **Admin → Legal** (from starter templates), shown at `/legal/...`; sign-up requires accepting the terms once they're published. Users can delete their account, owners their organisation.
- **Probes in other regions:** `ULM_PROBE_TOKEN=ulmp_... ulm-server probe -server https://app.example.com` on a small server elsewhere; a check is down only when two regions agree. See [docs/operations.md](docs/operations.md#uptime-probes-in-other-regions).
- **Website and growth (super-admin):** **Admin → Website** chooses who the home page speaks to (general, or agencies), its headline, the featured product pages, `/for-agencies`, comparison pages and a read-only demo at `/demo`. **Admin → Growth** shows sign-ups by `?ref=` source and how many connect a server, stay and pay. **Admin → Launch** can email new sign-ups that haven't connected anything. Texts for finding the first users: [docs/launch-kit.md](docs/launch-kit.md).

### Accounts, teams and API keys

- **Settings → Members:** invite people by email (or copy the link when the server has no SMTP) as owner, admin or viewer. One login can belong to several organisations; switch between them at the top right.
- **Settings → My account:** change your password and switch on **two-factor login** (authenticator app, with 10 recovery codes). Owners can require it for everyone in the organisation.
- **Settings → API keys:** create and revoke ingest keys (agents, OpenTelemetry) and read keys (`Authorization: Bearer` on the API), with the last time each was used.
- **Settings → Organisation:** the plan, its limits and today's usage. Data over a limit is dropped (agents don't retry it) and the dashboard says so.
- **Sign-up:** `-signup open` lets anyone create an account and organisation (with email confirmation when SMTP is set); `off` (the default) and `invite` keep it to invitations and `ulm-server user create`.

### Running in production

See [docs/install.md](docs/install.md). In short:

- **HTTPS:** `-tls-domains app.example.com,ingest.example.com` gets Let's Encrypt certificates automatically; add `-listen :443` (the default is :8080; port 80 answers certificate challenges and redirects, see `-http-listen`). Or use `-tls-cert`/`-tls-key` with your own certificate. Or keep the server on `127.0.0.1:8080` behind a reverse proxy.
- **Agents:** a release build of the server hands out its own installer: `curl -sSL https://<server>/install.sh | sudo sh -s ulm_YOUR_KEY` sets up a locked-down systemd service. Docker images and a `docker-compose.yml` are included.
- **Backups:** `-backup-dir /var/backups/ulmetry` takes a daily online backup of everything (`-backup-every`, `-backup-keep`), also on demand from **Admin → Server**. Restore with `ulm-server restore -in <file> -data <new folder>`. See [docs/operations.md](docs/operations.md).
- **Admin** (super-admins only): every organisation (plan, trial, suspend, delete), plans with limits, users, and **Server**: memory, ingest rates, storage per organisation, rollup progress, backups and the Go profiler (`/debug/pprof/`).
- **As a SaaS:** `-saas -app-domain app.example.com -ingest-domain ingest.example.com` opens sign-up, puts the dashboard and data intake on two names with automatic HTTPS, and blocks uptime checks of private addresses; plans and limits are set under **Admin → Plans**. See [docs/operations.md](docs/operations.md#accounts-and-organisations).

## Commands

| Command | What it does |
|---|---|
| `make build` | Server for this OS + Linux agent |
| `make test` | All Go tests |
| `make bench` | Hot-path benchmarks (parsers, ingest, query) |
| `make run-server` / `make run-agent` | Dev server / agent in WSL |
| `make web` | Build the dashboard |
| `make tracegen KEY=ulm_...` | Send demo OpenTelemetry traces to a local server |
| `make stripefake` | A local stand-in for Stripe, to try billing without an account |
| `make wp-test KEY=ulm_... SERVER=http://127.0.0.1:8080` | Check the WordPress plugin's core against a running server (PHP with curl) |
| `make proto` | Regenerate Protobuf code (needs `protoc`, `protoc-gen-go`, `protoc-gen-go-vtproto`) |
| `make release` | Linux amd64 + arm64: servers with the agents built in (for `install.sh`), agents, and tarballs in `dist/` |
| `go run ./bench/loadgen ...` | Load tests behind [docs/BENCHMARKS.md](docs/BENCHMARKS.md) |

Server CLI: `ulm-server serve | init | key create | key revoke | user create [-super-admin] | backup | restore | probe | version` (`-h` on any command lists its flags; some flags also read an env var, shown there).
An uptime probe in another region: `ULM_PROBE_TOKEN=ulmp_... ulm-server probe -server https://app.example.com` (`-server` can also come from `ULM_SERVER`; `-debug` for more logging).

## Running an agent on a real server

With a release build of the server: `curl -sSL https://<server>/install.sh | sudo sh -s ulm_YOUR_KEY`. By hand:

```bash
ULM_SERVER=https://ingest.example.com ULM_API_KEY=ulm_... ./ulm-agent-linux-amd64
```

Settings can also go in `/etc/ulmetry/agent.yaml` (see `deploy/dev/agent.yaml` for every option). Agent env vars: `ULM_SERVER`, `ULM_API_KEY`, `ULM_HOSTNAME`, `ULM_STATE_DIR`, `ULM_PROC_ROOT`, `ULM_SYS_ROOT`.

## Layout

```
cmd/ulm-agent, cmd/ulm-server   binaries
internal/agent/                 procfs parsers, host + process collectors, shipper, config
internal/ingest/                agent ingest endpoint
internal/otlp/, internal/traces/ OTLP receiver (gRPC + HTTP), trace pipeline (request metrics, tail sampling)
internal/store/                 sqlstore (SQLite config DB), metricstore (TSDB per org), logstore, tracestore
internal/hosts/, internal/auth/ live host registry, API-key + session caches
internal/query/, internal/api/  PromQL-subset engine, REST API
internal/alert/, internal/uptime/ alert rules and notifications, uptime checks
internal/backup/, internal/agentconf/, internal/agentdist/ backups, remote agent config, installer
internal/server/                wiring, HTTP(S) server, background jobs
proto/                          agent ↔ server Protobuf schema, OTLP trace messages
deploy/                         systemd unit, dev configs; Dockerfile + docker-compose.yml at the root
bench/loadgen/, tools/tracegen/ load generator, demo trace generator
web/                            Preact + uPlot dashboard
```
