# Ulmetry

A fast, self-hosted monitoring platform: host metrics and logs today; APM traces, uptime checks and alerts in later milestones. Two static Go binaries, with no external database. The design lives in [`docs/PLAN.md`](docs/PLAN.md) and the progress log in [`docs/CHANGELOG.md`](docs/CHANGELOG.md).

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

For hot-reload dashboard work, run `cd web && npm run dev`. That serves on :5173 and proxies `/api` to :8080.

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

## Commands

| Command | What it does |
|---|---|
| `make build` | Server for this OS + Linux agent |
| `make test` | All Go tests |
| `make bench` | Hot-path benchmarks (parsers, ingest, query) |
| `make run-server` / `make run-agent` | Dev server / agent in WSL |
| `make web` | Build the dashboard |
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
internal/store/                 sqlstore (SQLite config DB), metricstore (TSDB per org)
internal/hosts/, internal/auth/ live host registry, API-key + session caches
internal/query/, internal/api/  PromQL-subset engine, REST API
internal/server/                wiring, HTTP server, background jobs
proto/                          agent ↔ server Protobuf schema
web/                            Preact + uPlot dashboard
```
