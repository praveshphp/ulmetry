# Running Ulmetry

## Backups

A backup is one `.tar.zst` file. It holds the config database, the secret key and every organisation's metrics (raw and rollups), logs and traces.

- **Scheduled:** start the server with `-backup-dir /var/backups/ulmetry`. It backs up every 24 h (`-backup-every`) and keeps the newest 7 (`-backup-keep`). The server keeps running and taking data while it backs up: each store writes a consistent snapshot first, mostly as hard links, so it takes seconds and little extra space.
- **On demand:** **Admin → Server → Back up now** (super-admins only). The same page lists backups for download.
- **Stopped server:** `ulm-server backup -data /var/lib/ulmetry -out /var/backups/ulmetry`.
- **Off-site:** copy the files elsewhere, e.g. `rclone copy /var/backups/ulmetry remote:ulmetry` from a cron job. Backups contain the secret key and all data: keep them private.

**Restore** into a new, empty folder, then start the server on it:

```bash
ulm-server restore -in ulmetry-backup-20261205-030000.tar.zst -data /var/lib/ulmetry-restored
ulm-server serve -data /var/lib/ulmetry-restored
```

## Upgrades

Replace the binary and restart (`sudo systemctl restart ulm-server`). Database migrations run on start. Agents keep running across server restarts: they buffer in memory and spill to disk (200 MB) while the server is away. To upgrade agents, run the install line again on each host.

## Retention and rollups

| Data | Default | Flag |
|---|---|---|
| Raw metrics (10 s) | 15 days | `-retention` |
| 1-minute rollups | 90 days | `-retention-1m` |
| 1-hour rollups | 1 year | `-retention-1h` |
| Logs | 7 days | `-log-retention` |
| Traces (sampled) | 3 days | `-trace-retention` |

An hourly job turns raw metrics older than about 2 hours into 1-minute and 1-hour rollups. Counters keep their last value per bucket (so rates stay exact); gauges keep the average (short spikes are smoothed on long ranges). Charts read raw data up to 6 h, 1-minute rollups up to 7 days, and 1-hour rollups beyond; the most recent hours always come from raw data. Progress is shown per organisation on the Server page.

## Sizing

See [BENCHMARKS.md](BENCHMARKS.md). A 2-vCPU / 4 GB server handles hundreds of hosts at normal rates. Plan disk at about 75 MB per host plus about 25 MB per log line per second, per host.

## Accounts and organisations

**Who manages what:**

- A **super-admin** manages the whole server under **Admin**: organisations, plans, users, backups. The login `ulm-server init` creates is one; servers upgraded from milestone 6 made the owners of the first organisation super-admins. Add more with `ulm-server user create -email … -super-admin` (also works for an existing login) or the checkbox under **Admin → Users**.
- In each organisation, **owners** manage members and organisation settings, **admins** change everything else (checks, alerts, dashboards, keys), **viewers** only look. One login can belong to several organisations with a different role in each.

**How people get accounts** (`-signup`):

| Mode | Who can create an account |
|---|---|
| `off` (default) | Invitations (**Settings → Members**) and `ulm-server user create` |
| `invite` | The same; the login page says to ask for an invitation |
| `open` (default with `-saas`) | Anyone: the sign-up page creates a login and an organisation they own |

**Email:** with SMTP set (`ULM_SMTP_*`), new sign-ups confirm their address before they can log in, and invitations and password resets are emailed. Without SMTP, nobody needs to confirm, the inviter gets the invitation link to pass on, and a super-admin can make a reset link under **Admin → Users**. Links work once: confirmations for 48 hours, resets for an hour, invitations for 7 days.

**Two-factor login:** anyone can switch it on under **Settings → My account** (authenticator app plus 10 recovery codes). An owner can require it for the whole organisation; members without it then only see their account page until they set it up. If someone loses their phone and codes, a super-admin can turn it off for them under **Admin → Users**.

**Protection:** password attempts are limited per account (10, then one a minute) and per IP address (30, then one every 10 seconds). Sign-ups are limited to 5 per IP address (then one every 10 minutes) and "email me a link" requests to 5 (then one every 5 minutes). Behind a reverse proxy, set `-trust-proxy` so the real client address is used.

## Plans and limits

Under **Admin → Plans** a super-admin defines plans. Every limit is optional (0 = unlimited):

| Limit | Applied |
|---|---|
| Hosts | a new host over the limit is refused |
| Metric samples per second | averaged over a minute (a bucket holds 60 seconds' worth) |
| Log bytes per day, trace spans per day | per UTC day, counted on log message text and on spans received |
| Uptime checks, shortest check interval | when checks are created or changed |
| Trial days | new organisations on the default plan get a trial; when it ends, data stops until the organisation moves to a plan without a trial |

Organisations without a plan use the **default** plan; with no plan at all, nothing is limited (the self-hosted default). Changes apply within seconds.

Data over a limit is **dropped**, not queued: the server answers `429` with an `Ulm-Drop: 1` header, and agents drop that batch instead of retrying it (OpenTelemetry exporters get a "partial success" reply). Usage is counted per day (**Settings → Organisation** shows today's usage, the last two weeks and anything dropped), and the dashboard warns for 10 minutes after a drop. Checking the limits costs about 0.2 µs per request.

**Under Admin → Organisations** a super-admin can also:

- **Extend a trial** (+14 days from today or from its end, whichever is later).
- **Suspend** an organisation, with a reason its users see. Its members can still sign in and read their data, but nothing new is accepted, settings are read-only, and its uptime checks and alert rules stop. **Resume** undoes it.
- **Delete** an organisation (type its slug to confirm). This removes its records and data folder for good; only a backup can bring it back.

## The Server page

Super-admins see it under **Admin → Server**:

- the version, uptime and memory;
- ingest rates (samples, log lines and spans per second);
- storage per organisation and rollup progress;
- backups;
- a link to the Go profiler.

**Profiling:** `/debug/pprof/` is available to super-admins only. To capture a 30-second CPU profile, download it from that page, or use `go tool pprof` with your session cookie.

## Remote agent config

Settings written in the dashboard (**Setup → Server agent**, or a host page) override sections of each agent's local `agent.yaml`:

- **Allowed:** `interval`, `process_interval`, `top_processes`, `logs`, `apm`, `checks`. A section given replaces the local one.
- **Never allowed:** the server URL, the key and local paths.
- **Validation:** the server checks the YAML with the agent's own rules before saving.
- **Delivery:** agents fetch changes within about 10 seconds, keep them in their state folder (they survive restarts), and report the version they run. The host page shows "Agent up to date" or "Waiting for the agent".

## Troubleshooting

- **Agent not showing up:** `journalctl -u ulm-agent`. A "server rejected API key" message means the key is wrong or revoked; connection errors mean a network, firewall or TLS problem.
- **`install.sh` says the build has no agent binaries:** the server wasn't built with `make release`.
- **Certificates not issued:** both names must resolve to this server, and ports 80 and 443 must be reachable from the internet.
