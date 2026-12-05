# Benchmarks

Measured on 2026-12-05 (milestone 6) against the targets in [PLAN.md](PLAN.md#performance-targets).

**Setup.** The plan's targets are for a 2 vCPU / 4 GB server. These runs used a Windows 11 development machine with the server limited to two cores (`GOMAXPROCS=2`). The load generator ran on the same machine, and the agent ran in WSL2. Treat the numbers as an approximation of a small VPS; the same tools reproduce them on real hardware (see "Reproducing" below).

| Target | Goal | Measured | |
|---|---|---|---|
| Agent footprint | < 15 MB RAM, < 0.5% of one core | **14.8 MB** RSS (peak), **0.20%** of one core over 60 s | met (memory with little margin) |
| Metric ingest | 100k samples/s | **1.09 M samples/s** over HTTP (200 hosts, 32 senders), p99 request 3.8 ms | met |
| Log ingest | 20k lines/s | **2.14 M lines/s** over HTTP (batches of 500), p99 request 37 ms | met |
| Chart load, 24 h, 10 series | p95 < 200 ms | **p95 2.2 ms** (p50 1.1 ms); 24 h of 20 hosts × 9 CPU series: p95 20 ms | met |
| Log search, 7 days, text | p95 < 1 s | rare word **p95 46 ms**; common word p95 4.3 ms; phrase p95 2.3 ms (3 M lines) | met |
| Trace lookup by ID | < 50 ms | **3.6 ms** among 200k traces (store benchmark) | met |
| Alert latency | < 60 s | by design: rules run every 30 s on in-memory data and send at once; observed in the M3 end-to-end test | met by design, not re-measured |
| Server RAM, 20 hosts | < 300 MB | **37 MB** working set (Go heap 14 MB) after 3 min of 20 hosts reporting every 10 s | met |
| Disk use | ~1 GB per host per month | about **75 MB** per host at steady state (see below) | met |

All counts were cross-checked against the server's own counters (Server page): every sample and line the generator sent was accepted.

## Disk use per host

- Metrics compress to **3.0 bytes per sample** after compaction, including index overhead (`BenchmarkDiskBytesPerSample`: 50 series, one day, mixed constants, counters and noisy gauges).
- A host sends about 60 series every 10 s, so with the default retention:
  - raw, 15 days: 7.8 M samples, about 24 MB;
  - 1-minute rollups, 90 days: 7.8 M samples, about 24 MB;
  - 1-hour rollups, 1 year: 0.5 M samples, about 2 MB.
- Logs are stored at **16 bytes per line** for short synthetic lines; allow about 40 for real access-log lines. At one line per second, 7 days of logs is about 24 MB.

The total is about 50 MB of metrics plus about 25 MB of logs per host, well under 1 GB. Busy log sources dominate: 10 lines per second means about 240 MB.

## Log scrubbing (milestone 9)

`go test -bench . ./internal/scrub` on one core of the development machine, for a 105-byte access-log line:

| What is scrubbed | Clean line | Line with an email, IP and token |
|---|---|---|
| Emails only | 7 ns | |
| Emails and tokens (SaaS default) | about 185 ns | |
| Everything (emails, IPs, tokens, cards) | 445 ns, 0 allocations | 566 ns, 2 allocations |

With everything on, one core scrubs about 2 million lines per second, well above the 20k lines/s target; with scrubbing off nothing runs.

## Caveats

- **Windows only:** each open TSDB preallocates 128 MB head-chunk files (Prometheus does this on Windows for memory-mapping). The Server page shows that size. On Linux, the preallocation is a few kilobytes.
- The ingest tests send synthetic data as fast as possible; real agents send every 10 s. They show headroom, not expected load.
- Query tests shift the time range on every run, so the 10-second result cache never answers; real dashboards hit the cache often.

## Reproducing

```bash
go build -o bin/loadgen ./bench/loadgen
ulm-server init -data ./data-bench -email bench@example.com -password '<pick one>'   # prints an ingest key
loadgen seed -data ./data-bench -hosts 20 -metric-hours 24 -log-days 7 -log-rate 0.25    # server stopped
GOMAXPROCS=2 ulm-server serve -data ./data-bench -listen 127.0.0.1:8095 -otlp-grpc "" -otlp-http ""
loadgen query  -url http://127.0.0.1:8095 -email bench@example.com -password '<pick one>'
loadgen ingest -url http://127.0.0.1:8095 -key ulm_... -hosts 200 -workers 32 -duration 20s
loadgen hold   -url http://127.0.0.1:8096 -key ulm_... -hosts 20 -duration 3m             # on a fresh server
go test -run '^$' -bench BenchmarkDiskBytesPerSample -benchtime=1x ./internal/store/metricstore
make bench   # all hot-path micro-benchmarks
```
