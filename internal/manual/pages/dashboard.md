# Using the dashboard

A tour of every page, left to right in the top menu. Pick a time range (15m, 1h, 6h, 24h, 7d…) at the top of most pages; charts refresh by themselves. The sun or moon button at the top right switches light and dark.

## Hosts

![Hosts: every machine with CPU, memory, disk and status](img/hosts.jpg)

One tile per machine with an agent: online or offline, and meters for CPU, memory and disk. The numbers at the top count hosts and offline hosts. Click a tile for the host's page.

### A host's page

![A host: charts, disks, processes and containers](img/host-detail.jpg)

- **Charts:** CPU, memory, load, disk I/O, network, per minute or finer.
- **Filesystems:** space and inodes per disk.
- **Processes:** the top processes by CPU and memory.
- **Containers:** Docker containers with state, health and restarts.
- **Agent settings for this host:** logs, checks and APM routes for this machine only.
- **Remove host:** for a machine that is gone for good.

## Dashboards

Your own pages of charts. **New dashboard**, then **Add panel**: pick a metric (for example `system_cpu_percent`), optionally filter by host, choose a chart type, **Add to dashboard**, then **Save**.

![A custom dashboard](img/dashboards.jpg)

## Logs

![Logs: search, filters and a live view](img/logs.jpg)

- **Search** by words (`timeout`) or an exact phrase in quotes (`"Fatal error"`).
- **Filter** by host, service and level.
- The bar chart shows how many lines matched over time.
- **Load older** at the bottom goes further back.
- **Go live** streams new lines as they are written. Press it again to stop.
- Click a line to see all its fields; a trace ID links to its trace.

## APM

![APM: request rate, errors and latency per endpoint](img/apm.jpg)

Each service (from access logs or OpenTelemetry) with its requests per minute, error rate and p95 response time. Click a service to see its endpoints, sorted by total time spent (the ones worth fixing first). Click an endpoint for its charts and slowest traces.

## Traces

![A trace waterfall](img/trace.jpg)

One request from start to end: every database query, cache call and call to another service, as bars on a time line. The slow part is the longest bar. **View logs** shows the log lines written during it.

## Uptime

![Uptime: checks, response times and uptime](img/uptime.jpg)

Your website and port checks. Click one for its response time chart, results per region, incidents and certificate expiry. The **Public status page** section (below the checks) turns on a page for your customers. See [Uptime and alerts](/docs/uptime-alerts).

## Alerts

![Alerts: firing now, rules, channels and silences](img/alerts.jpg)

| Tab | What it is |
|---|---|
| **Firing now** | alerts that are open right now |
| **Rules** | what to watch (CPU above 90 %, site down, "Fatal error" in logs…) |
| **Channels** | where messages go: Slack, Telegram, Discord, email, webhook |
| **Silences** | pause alerts for a rule or host (maintenance) |
| **History** | every alert that fired and when it was resolved |

## Setup

How to connect things: the agent install command, the WordPress plugin, OpenTelemetry settings for apps, and **Server agent** settings that apply to all your agents.

## Settings

Organisation, members, API keys, billing and your own account. See [Hosted customer guide](/docs/hosted#your-organisation-s-settings).

## Admin

Only for super-admins. See [Super-admin guide](/docs/super-admin).
