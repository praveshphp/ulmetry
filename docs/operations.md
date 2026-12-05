# Running Ulmetry

## Backups

A backup is one `.tar.zst` file. It holds the config database, the secret key and every organisation's metrics (raw and rollups), logs and traces.

- **Scheduled:** start the server with `-backup-dir /var/backups/ulmetry`. It backs up every 24 h (`-backup-every`) and keeps the newest 7 (`-backup-keep`). The server keeps running and taking data while it backs up: each store writes a consistent snapshot first, mostly as hard links, so it takes seconds and little extra space.
- **On demand:** **Server → Back up now** (server admin only). The same page lists backups for download.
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

## The Server page

Server admins (owners of the first organisation, until accounts arrive in milestone 7) see **Server** in the menu:

- the version, uptime and memory;
- ingest rates (samples, log lines and spans per second);
- storage per organisation and rollup progress;
- backups;
- a link to the Go profiler.

**Profiling:** `/debug/pprof/` is available to the server admin only. To capture a 30-second CPU profile, download it from that page, or use `go tool pprof` with your session cookie.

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
