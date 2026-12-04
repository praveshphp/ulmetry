# Changelog

One dated line (or short block) per milestone.

- 2026-12-04: **Milestone 1 (Core metrics) done.** `ulm-agent` collects CPU, memory, load, disk I/O, network, filesystem and top-process data from /proc and ships zstd Protobuf over HTTP/2 (10.6 MB RSS in WSL). `ulm-server` stores it in one Prometheus TSDB per org, resolves the org from the ingest key, and serves a login-protected Preact + uPlot dashboard (Overview tiles + host pages) with a PromQL-subset query API. CLI: `init`, `key create/revoke`, `user create`. 45 tests; ingest benchmark ~1.9M samples/s.
- 2026-12-04: Project renamed PulseWatch → Ulmetry. Module `github.com/praveshphp/ulmetry`. Plan decisions recorded (upstream PromQL engine with subset check, vtprotobuf, TSDB per org opened on demand, SHA-256 key hashing; disk spill/install.sh/TLS deferred).
