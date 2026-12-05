// Package containers collects per-container metrics from the Docker Engine
// API: CPU, memory, network and disk rates, restarts, health and state.
package containers

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/agent/dockerapi"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

const (
	maxContainers = 200 // bound series counts on hosts with many old containers
	parallelStats = 8
)

// Collector is used from the agent's metrics loop (one goroutine).
type Collector struct {
	client *dockerapi.Client
	log    *slog.Logger
	prev   map[string]counters // by container ID
}

// counters are the cumulative values of the previous reading.
type counters struct {
	cpuTotal, system   uint64
	rx, tx, read, writ uint64
	at                 time.Time
}

// New returns a collector using client.
func New(client *dockerapi.Client, log *slog.Logger) *Collector {
	return &Collector{client: client, log: log, prev: map[string]counters{}}
}

type result struct {
	sum   dockerapi.Summary
	info  dockerapi.Info
	stats *dockerapi.Stats
	err   error
}

// Collect lists containers and returns their samples and snapshots. It
// stops waiting for Docker when ctx ends (the caller passes a short
// timeout so a slow daemon can't stall the metrics round).
func (c *Collector) Collect(ctx context.Context, now time.Time) ([]*pb.Sample, []*pb.Container, error) {
	list, err := c.client.List(ctx, true)
	if err != nil {
		return nil, nil, err
	}
	if len(list) > maxContainers {
		list = list[:maxContainers]
	}

	// Inspect every container and fetch stats for running ones, a few at a
	// time in parallel.
	results := make([]result, len(list))
	sem := make(chan struct{}, parallelStats)
	var wg sync.WaitGroup
	for i, s := range list {
		wg.Add(1)
		go func(i int, s dockerapi.Summary) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r := result{sum: s}
			r.info, r.err = c.client.Inspect(ctx, s.ID)
			if r.err == nil && s.State == "running" {
				st, err := c.client.OneShotStats(ctx, s.ID)
				if err == nil {
					r.stats = &st
				}
			}
			results[i] = r
		}(i, s)
	}
	wg.Wait()

	var samples []*pb.Sample
	var snaps []*pb.Container
	seen := map[string]bool{}
	for _, r := range results {
		if r.err != nil {
			continue // removed meanwhile
		}
		seen[r.sum.ID] = true
		s, snap := c.describe(r, now)
		samples = append(samples, s...)
		snaps = append(snaps, snap)
	}
	for id := range c.prev {
		if !seen[id] {
			delete(c.prev, id)
		}
	}
	return samples, snaps, nil
}

func (c *Collector) describe(r result, now time.Time) ([]*pb.Sample, *pb.Container) {
	name := strings.TrimPrefix(firstOr(r.sum.Names, r.sum.ID), "/")
	service := r.sum.Labels["com.docker.compose.service"]
	if service == "" {
		service = name
	}
	health := ""
	if r.info.State.Health != nil {
		health = r.info.State.Health.Status
	}
	snap := &pb.Container{
		Id: shortID(r.sum.ID), Name: name, Image: r.sum.Image, Service: service, State: r.sum.State,
		Health: health, RestartCount: uint32(r.info.RestartCount),
	}
	if !r.info.State.StartedAt.IsZero() && r.sum.State == "running" {
		snap.StartedAtUnix = r.info.State.StartedAt.Unix()
	}

	var out []*pb.Sample
	add := func(metric string, v float64) {
		out = append(out, &pb.Sample{Name: metric, Value: v, Labels: []*pb.Label{
			{Name: "container", Value: name}, {Name: "service", Value: service}}})
	}
	add("container_up", b2f(r.sum.State == "running"))
	add("container_restarts_total", float64(r.info.RestartCount))
	add("container_unhealthy", b2f(health == "unhealthy"))
	if r.stats == nil {
		return out, snap
	}

	st := r.stats
	var rx, tx, rd, wr uint64
	for _, n := range st.Networks {
		rx += n.RxBytes
		tx += n.TxBytes
	}
	for _, b := range st.Blkio.ServiceBytes {
		switch strings.ToLower(b.Op) {
		case "read":
			rd += b.Value
		case "write":
			wr += b.Value
		}
	}
	cur := counters{cpuTotal: st.CPU.Usage.Total, system: st.CPU.System, rx: rx, tx: tx, read: rd, writ: wr, at: now}
	mem := st.MemoryUsed()
	snap.MemBytes, snap.MemLimitBytes = mem, st.Memory.Limit
	add("container_memory_used_bytes", float64(mem))
	if st.Memory.Limit > 0 && st.Memory.Limit < 1<<62 {
		add("container_memory_limit_bytes", float64(st.Memory.Limit))
	}
	if snap.StartedAtUnix > 0 {
		add("container_uptime_seconds", now.Sub(time.Unix(snap.StartedAtUnix, 0)).Seconds())
	}

	// Rates need the previous reading of the same container.
	prev, ok := c.prev[r.sum.ID]
	c.prev[r.sum.ID] = cur
	if !ok {
		return out, snap
	}
	elapsed := now.Sub(prev.at).Seconds()
	if elapsed <= 0 {
		return out, snap
	}
	// CPU % of one core, like `docker stats`: container CPU time over host
	// CPU time, times the number of CPUs.
	if dSys := delta(cur.system, prev.system); dSys > 0 {
		cpus := float64(max(st.CPU.OnlineCPUs, 1))
		pct := float64(delta(cur.cpuTotal, prev.cpuTotal)) / float64(dSys) * cpus * 100
		snap.CpuPercent = pct
		add("container_cpu_percent", pct)
	}
	add("container_network_receive_bytes_per_second", float64(delta(rx, prev.rx))/elapsed)
	add("container_network_transmit_bytes_per_second", float64(delta(tx, prev.tx))/elapsed)
	add("container_disk_read_bytes_per_second", float64(delta(rd, prev.read))/elapsed)
	add("container_disk_write_bytes_per_second", float64(delta(wr, prev.writ))/elapsed)
	return out, snap
}

// delta returns cur-prev, or 0 if the counter went backwards (restart).
func delta(cur, prev uint64) uint64 {
	if cur < prev {
		return 0
	}
	return cur - prev
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func firstOr(s []string, def string) string {
	if len(s) > 0 {
		return s[0]
	}
	return def
}
