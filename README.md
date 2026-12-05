# Ulmetry

A fast, self-hosted monitoring platform: host and container metrics, logs, access-log APM, uptime checks and alerts today; OpenTelemetry traces in the next milestone. Two static Go binaries, with no external database. The design lives in [`docs/PLAN.md`](docs/PLAN.md) and the progress log in [`docs/CHANGELOG.md`](docs/CHANGELOG.md).

## Quick start (local development on Windows + WSL2)

You need Go, GNU make, Node.js (for the dashboard) and WSL2 Ubuntu (the agent reads Linux `/proc`).

```bash
make web            # build the dashboard (web/dist, embedded in the server)
make build          # bin/ulm-server(.exe) + bin/ulm-agent-linux-amd64

# First run only: create your org, a login and an ingest key
./bin/ulm-server init -data ./data -email you@example.com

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

**APM** needs no code changes in your apps. Every access-log line the agent ships with `parser: access` (Nginx, OpenLiteSpeed, Apache combined format) also becomes request metrics per service and route: requests per minute, 5xx and 4xx rates, and p50/p95/p99 latency. For latency, add the request time to the log format (Nginx: `$request_time` at the end of `log_format`). The **APM** page lists services, then endpoints sorted by total time spent, then charts per endpoint. URLs are grouped automatically (`/post/123` → `/post/:id`, static files → `(static)`). You can add your own patterns:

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

## Commands

| Command | What it does |
|---|---|
| `make build` | Server for this OS + Linux agent |
| `make test` | All Go tests |
| `make bench` | Hot-path benchmarks (parsers, ingest, query) |
| `make run-server` / `make run-agent` | Dev server / agent in WSL |
| `make web` | Build the dashboard |
| `make tracegen KEY=ulm_...` | Send demo OpenTelemetry traces to a local server |
| `make proto` | Regenerate Protobuf code (needs `protoc`, `protoc-gen-go`, `protoc-gen-go-vtproto`) |
| `make release` | Static Linux amd64 + arm64 binaries in `dist/` |

Server CLI: `ulm-server serve | init | key create | key revoke | user create | version` (`-h` on any command lists its flags).

## Running an agent on a real server

```bash
ULM_SERVER=https://ingest.example.com ULM_API_KEY=ulm_... ./ulm-agent-linux-amd64
```

You can also put the same settings in `/etc/ulmetry/agent.yaml` (see `deploy/dev/agent.yaml` for every option). The systemd installer comes in a later milestone.

## Layout

```
cmd/ulm-agent, cmd/ulm-server   binaries
internal/agent/                 procfs parsers, host + process collectors, shipper, config
internal/ingest/                agent ingest endpoint
internal/otlp/, internal/traces/ OTLP receiver (gRPC + HTTP), trace pipeline (request metrics, tail sampling)
internal/store/                 sqlstore (SQLite config DB), metricstore (TSDB per org), logstore, tracestore
internal/hosts/, internal/auth/ live host registry, API-key + session caches
internal/query/, internal/api/  PromQL-subset engine, REST API
internal/server/                wiring, HTTP server, background jobs
proto/                          agent ↔ server Protobuf schema, OTLP trace messages
tools/tracegen/                 demo trace generator (official OpenTelemetry SDK)
web/                            Preact + uPlot dashboard
```
