# API

The dashboard uses this API, so anything it does can be scripted.

**Conventions:**

- Requests and responses are JSON.
- Times are Unix seconds or RFC 3339 in query parameters, and RFC 3339 or Unix milliseconds in responses (as named).
- Errors look like `{"error": "message"}`, with 400 for bad input, 401 when not signed in, 403 for missing permission and 404 for unknown or other-organisation IDs.
- Every list and search is bounded by a time range and a limit.

**Authentication:**

- **Dashboard and API:** a session cookie from `POST /api/v1/auth/login` with `{"email", "password"}`.
- **Agents and OTLP:** `Authorization: Bearer <ingest key>`.

The organisation always comes from the session or key, never from the request.

**Roles:**

- Every signed-in user can read.
- *Owners and admins* can change settings (marked ✎).
- The *server admin* (owner of the first organisation) manages backups and profiling (marked ★).

## Auth

| | |
|---|---|
| `POST /api/v1/auth/login` | `{email, password}` → session cookie |
| `POST /api/v1/auth/logout` | ends the session |
| `GET /api/v1/auth/me` | user (`role`, `admin`) and organisation |
| `GET /api/v1/health` | liveness, no auth |

## Hosts and metrics

| | |
|---|---|
| `GET /api/v1/hosts` | hosts with live headline values |
| `GET /api/v1/hosts/{id}` | one host: filesystems, processes, containers, local checks, `agent_config` sync status |
| `GET /api/v1/metrics/query_range?query=&start=&end=[&step=]` | PromQL subset (`rate`, `*_over_time`, `sum/avg/max/min/count by`, `histogram_quantile`, …); `$window` expands to the step. Ranges up to 400 days; the resolution (raw, 1 m, 1 h) is chosen automatically. Columnar result: `{start, end, step, series: [{labels, values}]}` |
| `GET /api/v1/metrics/names` | metric names seen in the last day |

## Logs

| | |
|---|---|
| `GET /api/v1/logs/search?start=&end=&q=&host=&service=&level=&limit=&cursor=` | newest first; `q` matches whole words and "quoted phrases"; up to 31 days |
| `GET /api/v1/logs/histogram?...&buckets=` | counts over time, same filters |
| `GET /api/v1/logs/labels` | services, sources, levels, hosts |
| `GET /api/v1/logs/tail?...` | live lines (Server-Sent Events) |

## APM and traces

| | |
|---|---|
| `GET /api/v1/apm/services?range=` | per service and source: rate, error rates, latency |
| `GET /api/v1/apm/endpoints?service=&range=[&source=]` | per route |
| `GET /api/v1/traces/search?start=&end=&service=&route=&errors=1&min_ms=&sort=slowest&limit=` | trace summaries |
| `GET /api/v1/traces/{id}` | every span of a trace |

## Uptime and status page

| | |
|---|---|
| `GET /api/v1/checks`, `GET /api/v1/checks/{id}` | checks with status and uptime |
| `POST /api/v1/checks` ✎, `PUT/DELETE /api/v1/checks/{id}` ✎ | manage checks |
| `POST /api/v1/checks/test` ✎ | run a check once without saving |
| `GET/PUT /api/v1/status-page` (PUT ✎) | public status page settings |
| `GET /api/v1/public/status/{slug}` | the public page's data, no auth |

## Alerts

| | |
|---|---|
| `GET /api/v1/alerts/active`, `GET /api/v1/alerts/history?before=` | firing alerts, history |
| `GET/POST /api/v1/alerts/rules` (POST ✎), `PUT/DELETE /api/v1/alerts/rules/{id}` ✎ | rules |
| `GET/POST /api/v1/alerts/channels` (POST ✎), `PUT/DELETE …/{id}` ✎, `POST …/{id}/test` ✎ | notification channels (secrets are never returned) |
| `GET/POST /api/v1/alerts/silences` (POST ✎), `DELETE …/{id}` ✎ | silences |

## Dashboards

| | |
|---|---|
| `GET /api/v1/dashboards` | list |
| `GET /api/v1/dashboards/{id}` | `{id, name, spec}`; `spec` is the layout (also the export format) |
| `POST /api/v1/dashboards` ✎ | `{name, spec}`; spec: `{version: 1, panels: [{id, title, type: timeseries\|stat\|logs\|uptime, width: 3\|4\|6\|12, unit, queries: [{query, label}], logs: {text, service, level}}]}`; queries may use `$host` and `$window` |
| `PUT/DELETE /api/v1/dashboards/{id}` ✎ | update, delete |

## Agent config

| | |
|---|---|
| `GET /api/v1/agent-config[?host_id=]` | `{config: {org_yaml, host_yaml, version}, allowed_keys}` |
| `PUT /api/v1/agent-config[?host_id=]` ✎ | `{yaml}`, validated; empty removes it |

## Server (★ server admin)

| | |
|---|---|
| `GET /api/v1/admin/server` | version, memory, ingest rates, storage per org, rollup progress, backup status |
| `GET /api/v1/admin/backups` | backup status and files |
| `POST /api/v1/admin/backups` | start a backup (202; poll the status) |
| `GET /api/v1/admin/backups/{name}` | download a backup |
| `GET /debug/pprof/…` | Go profiler |

## Ingest (ingest key)

| | |
|---|---|
| `POST /ingest/v1/metrics`, `POST /ingest/v1/logs` | agent batches: Protobuf, zstd, HTTP/2 |
| `GET /ingest/v1/config?host_id=` | the host's remote agent config |
| `POST /v1/traces`, gRPC `TraceService/Export` | OTLP traces (also on ports 4318 / 4317) |
| `GET /install.sh`, `GET /download/ulm-agent-linux-{amd64,arm64}` | agent installer (release builds), no auth |
