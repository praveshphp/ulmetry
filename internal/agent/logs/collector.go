package logs

import (
	"context"
	"log/slog"
	"time"

	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// Sink accepts batches for sending (the agent's shipper). Message is any
// vtprotobuf message; LogBatch satisfies it.
type Sink interface {
	EnqueueLogs(batch *pb.LogBatch) error
}

// Batch limits: one request carries at most this much.
const (
	maxBatchEntries = 2000
	maxBatchBytes   = 1 << 20
)

// Collector polls the file tailer and drains the Docker source every
// second, and hands the entries to the sink in batches.
type Collector struct {
	Tailer *Tailer // may be nil
	Docker *Docker // may be nil
	Pos    *Positions
	Sink   Sink
	Host   func() *pb.HostInfo // a fresh copy each call
	// APM, if set, sees every entry (access-log lines become request metrics).
	APM interface{ ObserveEntry(*pb.LogEntry) }
	Log *slog.Logger

	seq uint64
}

// Run collects until ctx is cancelled, then does a last poll, sends what it
// has and saves positions.
func (c *Collector) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	save := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	defer save.Stop()
	if c.Tailer != nil {
		defer c.Tailer.Close()
	}
	for {
		select {
		case <-ctx.Done():
			c.collect(time.Now())
			if err := c.Pos.Save(); err != nil {
				c.Log.Warn("save log positions", "err", err)
			}
			return
		case now := <-tick.C:
			c.collect(now)
		case <-save.C:
			if err := c.Pos.Save(); err != nil {
				c.Log.Warn("save log positions", "err", err)
			}
		}
	}
}

func (c *Collector) collect(now time.Time) {
	var entries []*pb.LogEntry
	if c.Tailer != nil {
		entries = c.Tailer.Poll(now)
	}
	if c.Docker != nil {
		entries = append(entries, c.Docker.Drain(20000)...)
	}
	if c.APM != nil {
		for _, e := range entries {
			c.APM.ObserveEntry(e)
		}
	}
	for len(entries) > 0 {
		n, size := 0, 0
		for n < len(entries) && n < maxBatchEntries && size < maxBatchBytes {
			size += len(entries[n].Message) + 64
			n++
		}
		c.seq++
		batch := &pb.LogBatch{Host: c.Host(), Entries: entries[:n], Seq: c.seq}
		if err := c.Sink.EnqueueLogs(batch); err != nil {
			c.Log.Error("enqueue log batch", "err", err)
		}
		entries = entries[n:]
	}
}
