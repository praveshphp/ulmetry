// Command loadgen measures ulm-server against the performance targets in
// docs/PLAN.md. Results are written up in docs/BENCHMARKS.md.
//
//	loadgen seed   -data ./data-bench -org 1          # server stopped: 24 h of metrics, 7 days of logs
//	loadgen ingest -url http://127.0.0.1:8095 -key ulm_... -duration 30s
//	loadgen query  -url http://127.0.0.1:8095 -email you@example.com -password ...
//	loadgen hold   -url http://127.0.0.1:8095 -key ulm_... -hosts 20 -duration 3m
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"

	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: loadgen seed|ingest|query|hold [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "seed":
		err = seed(os.Args[2:])
	case "ingest":
		err = ingest(os.Args[2:])
	case "query":
		err = query(os.Args[2:])
	case "hold":
		err = hold(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// ---------- shared ----------

// hostSeries are the series a typical agent sends (about the size of a
// real host: CPU modes, memory, load, disk, network, filesystems).
func hostSeries() []*pb.Sample {
	var out []*pb.Sample
	add := func(name string, kv ...string) {
		s := &pb.Sample{Name: name}
		for i := 0; i+1 < len(kv); i += 2 {
			s.Labels = append(s.Labels, &pb.Label{Name: kv[i], Value: kv[i+1]})
		}
		out = append(out, s)
	}
	add("system_cpu_usage_percent")
	for _, m := range []string{"user", "system", "iowait", "steal", "idle", "nice", "irq", "softirq"} {
		add("system_cpu_percent", "mode", m)
	}
	for _, n := range []string{"system_memory_used_percent", "system_memory_used_bytes", "system_memory_available_bytes", "system_memory_cached_bytes",
		"system_swap_used_percent", "system_load1", "system_load5", "system_load15", "system_processes_running", "system_processes_total", "system_uptime_seconds"} {
		add(n)
	}
	for _, d := range []string{"sda", "sdb"} {
		for _, n := range []string{"system_disk_read_bytes_per_second", "system_disk_write_bytes_per_second", "system_disk_reads_per_second", "system_disk_writes_per_second", "system_disk_busy_percent"} {
			add(n, "device", d)
		}
	}
	for _, i := range []string{"eth0", "docker0"} {
		for _, n := range []string{"system_network_receive_bytes_per_second", "system_network_transmit_bytes_per_second", "system_network_receive_packets_per_second", "system_network_transmit_packets_per_second"} {
			add(n, "interface", i)
		}
	}
	for _, m := range []string{"/", "/var", "/boot"} {
		for _, n := range []string{"system_filesystem_used_percent", "system_filesystem_used_bytes", "system_filesystem_size_bytes", "system_filesystem_free_bytes"} {
			add(n, "mountpoint", m)
		}
	}
	return out
}

func fillValues(samples []*pb.Sample, t float64) {
	for i, s := range samples {
		s.Value = 50 + 30*math.Sin(t/600+float64(i)) + rand.Float64()*5
	}
}

func hostInfo(i int) *pb.HostInfo {
	return &pb.HostInfo{Hostname: fmt.Sprintf("bench-%03d", i), MachineId: fmt.Sprintf("bench-machine-%03d", i), Os: "linux",
		Kernel: "6.8.0", Arch: "amd64", AgentVersion: "bench", CpuCores: 4, MemTotalBytes: 8 << 30}
}

type poster struct {
	url, key string
	client   *http.Client
	enc      *zstd.Encoder
	mu       sync.Mutex
}

func newPoster(url, key string) *poster {
	enc, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
	tr := &http.Transport{MaxIdleConnsPerHost: 64}
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetUnencryptedHTTP2(true) // like the agent: h2c
	return &poster{url: url, key: key, client: &http.Client{Transport: tr, Timeout: 30 * time.Second}, enc: enc}
}

func (p *poster) post(path string, raw []byte) (time.Duration, error) {
	p.mu.Lock()
	body := p.enc.EncodeAll(raw, nil)
	p.mu.Unlock()
	req, _ := http.NewRequest(http.MethodPost, p.url+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Content-Encoding", "zstd")
	req.Header.Set("Authorization", "Bearer "+p.key)
	start := time.Now()
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("status %d", resp.StatusCode)
	}
	return time.Since(start), nil
}

func pct(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	slices.Sort(d)
	return d[min(len(d)-1, int(float64(len(d))*p))]
}

// ---------- seed (offline) ----------

var words = []string{"GET", "POST", "/checkout", "/cart", "/products", "user", "session", "cache", "miss", "hit", "db", "query",
	"timeout", "retry", "payment", "order", "shipped", "queue", "worker", "job", "done", "started", "ok", "slow"}

func seed(args []string) error {
	fs := flag.NewFlagSet("seed", flag.ExitOnError)
	data := fs.String("data", "./data-bench", "data folder of a STOPPED server")
	org := fs.Int64("org", 1, "org id")
	hosts := fs.Int("hosts", 20, "hosts")
	hours := fs.Int("metric-hours", 24, "hours of metrics at 10 s")
	logDays := fs.Int("log-days", 7, "days of logs")
	logRate := fs.Float64("log-rate", 0.5, "log lines per second per host")
	fs.Parse(args)
	quiet := slog.New(slog.DiscardHandler)

	// Metrics straight into the org's TSDB, in time order.
	m := metricstore.New(*data, metricstore.Options{}, quiet)
	series := hostSeries()
	end := time.Now().Truncate(10 * time.Second)
	start := end.Add(-time.Duration(*hours) * time.Hour)
	n := 0
	t0 := time.Now()
	for ts := start; ts.Before(end); ts = ts.Add(10 * time.Second) {
		err := m.Use(*org, func(db *tsdb.DB) error {
			app := db.AppenderV2(context.Background())
			for h := 0; h < *hosts; h++ {
				fillValues(series, float64(ts.Unix()+int64(h*97)))
				for _, s := range series {
					kv := []string{"__name__", s.Name, "host", fmt.Sprintf("bench-%03d", h), "host_id", strconv.Itoa(1000 + h)}
					for _, l := range s.Labels {
						kv = append(kv, l.Name, l.Value)
					}
					app.Append(0, labels.FromStrings(kv...), 0, ts.UnixMilli(), s.Value, nil, nil, storage.AOptions{})
					n++
				}
			}
			return app.Commit()
		})
		if err != nil {
			return err
		}
	}
	m.Close()
	fmt.Printf("metrics: %d samples (%d hosts × %d series × %d h) in %s\n", n, *hosts, len(series), *hours, time.Since(t0).Round(time.Second))

	// Logs: lines spread over the last days, with a rare word sprinkled in
	// for search tests.
	lm := logstore.NewManager(*data, logstore.Options{}, quiet)
	lines := 0
	t0 = time.Now()
	logEnd := time.Now()
	logStart := logEnd.Add(-time.Duration(*logDays) * 24 * time.Hour)
	step := time.Duration(float64(time.Second) / (*logRate * float64(*hosts)))
	batch := make([]logstore.Record, 0, 5000)
	for ts := logStart; ts.Before(logEnd); ts = ts.Add(step) {
		h := lines % *hosts
		msg := fmt.Sprintf("%s %s %s took %dms %s", words[rand.IntN(len(words))], words[rand.IntN(len(words))], words[rand.IntN(len(words))], rand.IntN(900), words[rand.IntN(len(words))])
		level := "info"
		if lines%50 == 0 {
			level, msg = "error", msg+" error connection refused"
		}
		if lines%100000 == 7 {
			msg += " zebracorn" // rare token: about 1 in 100k lines
		}
		batch = append(batch, logstore.Record{
			Labels: logstore.Labels{HostID: int64(1000 + h), Host: fmt.Sprintf("bench-%03d", h), Service: "app", Source: "/var/log/app.log", Level: level},
			Entry:  logstore.Entry{Ts: ts.UnixNano(), Msg: msg},
		})
		lines++
		if len(batch) == cap(batch) {
			if err := lm.Append(*org, batch); err != nil {
				return err
			}
			batch = batch[:0]
			if lines%500000 == 0 {
				lm.Flush() // seal as we go, like a running server
			}
		}
	}
	if len(batch) > 0 {
		lm.Append(*org, batch)
	}
	lm.Flush()
	lm.Close()
	fmt.Printf("logs: %d lines over %d days in %s\n", lines, *logDays, time.Since(t0).Round(time.Second))
	return nil
}

// ---------- ingest (HTTP throughput) ----------

func ingest(args []string) error {
	fs := flag.NewFlagSet("ingest", flag.ExitOnError)
	u := fs.String("url", "http://127.0.0.1:8095", "server")
	key := fs.String("key", os.Getenv("ULM_API_KEY"), "ingest key")
	hosts := fs.Int("hosts", 200, "virtual hosts")
	workers := fs.Int("workers", 32, "concurrent senders")
	dur := fs.Duration("duration", 20*time.Second, "per phase")
	linesPer := fs.Int("lines", 500, "log lines per batch")
	fs.Parse(args)
	p := newPoster(*u, *key)
	series := hostSeries()

	run := func(name string, send func(w, i int) (int, time.Duration, error)) {
		var done, errs atomic.Int64
		var latMu sync.Mutex
		var lats []time.Duration
		ctx, cancel := context.WithTimeout(context.Background(), *dur)
		defer cancel()
		var wg sync.WaitGroup
		start := time.Now()
		for w := 0; w < *workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; ctx.Err() == nil; i++ {
					n, lat, err := send(w, i)
					if err != nil {
						if errs.Add(1) == 1 {
							fmt.Println(name, "first error:", err)
						}
						continue
					}
					done.Add(int64(n))
					latMu.Lock()
					lats = append(lats, lat)
					latMu.Unlock()
				}
			}(w)
		}
		wg.Wait()
		secs := time.Since(start).Seconds()
		fmt.Printf("%s: %.0f/s (%d in %.1fs), %d errors, request p50 %s p99 %s\n", name, float64(done.Load())/secs, done.Load(), secs, errs.Load(),
			pct(lats, 0.5).Round(time.Microsecond), pct(lats, 0.99).Round(time.Microsecond))
	}

	// Each worker owns hosts w, w+workers, ... and stamps strictly
	// increasing timestamps per host.
	last := make([]int64, *hosts)
	var lastMu sync.Mutex
	run("metric samples", func(w, i int) (int, time.Duration, error) {
		h := (w + i**workers) % *hosts
		lastMu.Lock()
		ts := max(time.Now().UnixMilli(), last[h]+1)
		last[h] = ts
		lastMu.Unlock()
		samples := make([]*pb.Sample, len(series))
		for j, s := range series {
			samples[j] = &pb.Sample{Name: s.Name, Labels: s.Labels, Value: rand.Float64() * 100}
		}
		b := &pb.MetricBatch{Host: hostInfo(h), TimestampMs: ts, Samples: samples, IntervalSeconds: 10}
		raw, _ := b.MarshalVT()
		lat, err := p.post("/ingest/v1/metrics", raw)
		return len(samples), lat, err
	})
	run("log lines", func(w, i int) (int, time.Duration, error) {
		h := (w + i**workers) % *hosts
		b := &pb.LogBatch{Host: hostInfo(h)}
		now := time.Now().UnixNano()
		for j := 0; j < *linesPer; j++ {
			b.Entries = append(b.Entries, &pb.LogEntry{TimestampNs: now + int64(j), Source: "/var/log/app.log", Service: "app", Level: "info",
				Message: fmt.Sprintf("%s %s %s took %dms", words[rand.IntN(len(words))], words[rand.IntN(len(words))], words[rand.IntN(len(words))], rand.IntN(900))})
		}
		raw, _ := b.MarshalVT()
		lat, err := p.post("/ingest/v1/logs", raw)
		return len(b.Entries), lat, err
	})
	return nil
}

// ---------- query (latency) ----------

func query(args []string) error {
	fs := flag.NewFlagSet("query", flag.ExitOnError)
	u := fs.String("url", "http://127.0.0.1:8095", "server")
	email := fs.String("email", "", "dashboard login")
	pass := fs.String("password", os.Getenv("ULM_BENCH_PASSWORD"), "password (env ULM_BENCH_PASSWORD)")
	runs := fs.Int("runs", 40, "runs per query")
	fs.Parse(args)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 60 * time.Second}
	body, _ := json.Marshal(map[string]string{"email": *email, "password": *pass})
	resp, err := c.Post(*u+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("login: %d", resp.StatusCode)
	}
	get := func(path string) (time.Duration, int, error) {
		start := time.Now()
		r, err := c.Get(*u + path)
		if err != nil {
			return 0, 0, err
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 200 {
			return 0, 0, fmt.Errorf("%s: %d %s", path, r.StatusCode, b)
		}
		return time.Since(start), len(b), nil
	}
	measure := func(name string, path func(i int) string) {
		var lats []time.Duration
		size := 0
		for i := 0; i < *runs; i++ {
			lat, n, err := get(path(i))
			if err != nil {
				fmt.Println(name, "error:", err)
				return
			}
			lats = append(lats, lat)
			size = n
		}
		fmt.Printf("%s: p50 %s, p95 %s (%d runs, %d-byte response)\n", name, pct(lats, 0.5).Round(time.Millisecond/10), pct(lats, 0.95).Round(time.Millisecond/10), *runs, size)
	}
	now := time.Now().Unix()
	// Each run shifts the range by a few minutes, so the 10 s result cache
	// never answers: every run reads the TSDB.
	chart := func(span int64, q string) func(int) string {
		return func(i int) string {
			end := now - int64(i)*300
			return "/api/v1/metrics/query_range?" + url.Values{"query": {q}, "start": {strconv.FormatInt(end-span, 10)}, "end": {strconv.FormatInt(end, 10)}}.Encode()
		}
	}
	tenHosts := `avg by (host) (avg_over_time(system_cpu_usage_percent{host=~"bench-00[0-9]"}[$window]))`
	measure("chart 24 h, 10 series (raw→1m rollups)", chart(86400, tenHosts))
	measure("chart 6 h, 10 series (raw)", chart(21600, tenHosts))
	measure("chart 24 h, all 20 hosts × 9 CPU series", chart(86400, `avg by (host, mode) (avg_over_time(system_cpu_percent[$window]))`))
	search := func(q string) func(int) string {
		return func(i int) string {
			return "/api/v1/logs/search?" + url.Values{"q": {q}, "start": {strconv.FormatInt(now-7*86400-int64(i), 10)}, "end": {strconv.FormatInt(now, 10)}, "limit": {"100"}}.Encode()
		}
	}
	measure("log search 7 days, rare word", search("zebracorn"))
	measure("log search 7 days, common word", search("timeout"))
	measure("log search 7 days, phrase", search(`"connection refused"`))
	return nil
}

// ---------- hold (steady state) ----------

func hold(args []string) error {
	fs := flag.NewFlagSet("hold", flag.ExitOnError)
	u := fs.String("url", "http://127.0.0.1:8095", "server")
	key := fs.String("key", os.Getenv("ULM_API_KEY"), "ingest key")
	hosts := fs.Int("hosts", 20, "hosts")
	dur := fs.Duration("duration", 3*time.Minute, "how long")
	logRate := fs.Int("log-lines", 5, "log lines per host per 10 s")
	fs.Parse(args)
	p := newPoster(*u, *key)
	ctx, cancel := context.WithTimeout(context.Background(), *dur)
	defer cancel()
	var wg sync.WaitGroup
	var sent, errs atomic.Int64
	for h := 0; h < *hosts; h++ {
		wg.Add(1)
		go func(h int) { // one goroutine per host, every 10 s like an agent
			defer wg.Done()
			series := hostSeries()
			time.Sleep(time.Duration(rand.IntN(10000)) * time.Millisecond) // spread hosts
			t := time.NewTicker(10 * time.Second)
			defer t.Stop()
			for {
				fillValues(series, float64(time.Now().Unix()+int64(h)))
				b := &pb.MetricBatch{Host: hostInfo(h), TimestampMs: time.Now().UnixMilli(), Samples: series, IntervalSeconds: 10}
				raw, _ := b.MarshalVT()
				if _, err := p.post("/ingest/v1/metrics", raw); err != nil {
					errs.Add(1)
				} else {
					sent.Add(1)
				}
				lb := &pb.LogBatch{Host: hostInfo(h)}
				for j := 0; j < *logRate; j++ {
					lb.Entries = append(lb.Entries, &pb.LogEntry{TimestampNs: time.Now().UnixNano() + int64(j), Source: "/var/log/app.log", Service: "app", Level: "info", Message: "request done ok"})
				}
				lraw, _ := lb.MarshalVT()
				p.post("/ingest/v1/logs", lraw)
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}(h)
	}
	wg.Wait()
	fmt.Printf("hold: %d hosts for %s, %d metric batches, %d errors\n", *hosts, *dur, sent.Load(), errs.Load())
	return nil
}
