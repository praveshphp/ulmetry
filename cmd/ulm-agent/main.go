// Command ulm-agent collects host metrics from /proc and ships them to
// ulm-server every interval.
//
//	ulm-agent -config /etc/ulmetry/agent.yaml
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/praveshphp/ulmetry/internal/agent/config"
	"github.com/praveshphp/ulmetry/internal/agent/host"
	"github.com/praveshphp/ulmetry/internal/agent/proc"
	"github.com/praveshphp/ulmetry/internal/agent/procfs"
	"github.com/praveshphp/ulmetry/internal/agent/ship"
	"github.com/praveshphp/ulmetry/internal/version"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

func main() {
	configPath := flag.String("config", "/etc/ulmetry/agent.yaml", "path to the YAML config file")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("ulm-agent", version.Version)
		return
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(1)
	}

	// Keep the agent small: a soft memory limit makes the GC work harder
	// before the heap grows past it. Respect GOMEMLIMIT if the user set one.
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(12 << 20)
	}

	// ctx is cancelled on Ctrl+C or `systemctl stop` (SIGTERM), which ends
	// the main loop cleanly.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cfg, log); err != nil {
		log.Error("agent stopped", "err", err)
		os.Exit(1)
	}
}

// agent bundles the collectors and the shipper for the main loop.
type agent struct {
	cfg      config.Config
	log      *slog.Logger
	hostC    *host.Collector
	procC    *proc.Collector
	shipper  *ship.Shipper
	info     *pb.HostInfo
	lastProc time.Time
}

func run(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	shipper, err := ship.New(cfg.Server, cfg.APIKey, cfg.BufferMaxBytes, log)
	if err != nil {
		return err
	}
	// Each collector gets its own FS because FS reuses one read buffer.
	hostFS := procfs.NewFS(cfg.ProcRoot, cfg.SysRoot)
	a := &agent{
		cfg:     cfg,
		log:     log,
		hostC:   host.New(hostFS, log),
		procC:   proc.New(procfs.NewFS(cfg.ProcRoot, cfg.SysRoot), cfg.TopProcesses),
		shipper: shipper,
	}

	// Prime the counters so the first real round already has rates.
	now := time.Now()
	a.hostC.Collect(now)
	if cfg.TopProcesses > 0 {
		if _, err := a.procC.Collect(now, 0); err != nil {
			log.Warn("process scan failed", "err", err)
		}
	}
	a.info = a.hostInfo(hostFS)
	log.Info("ulm-agent started", "version", version.Version, "server", cfg.Server,
		"host", a.info.Hostname, "interval", cfg.Interval)

	// Align rounds to wall-clock multiples of the interval (…:00, :10, :20)
	// so charts from different hosts line up.
	wait := time.Until(now.Truncate(cfg.Interval).Add(cfg.Interval))
	select {
	case <-ctx.Done():
		return nil
	case <-time.After(wait):
	}

	ticker := time.NewTicker(cfg.Interval)
	defer ticker.Stop()
	a.round(ctx, time.Now())
	for {
		// select blocks until one of the channels is ready.
		select {
		case <-ctx.Done():
			log.Info("shutting down")
			return nil
		case t := <-ticker.C:
			a.round(ctx, t)
		}
	}
}

// round collects one batch and tries to send everything queued.
func (a *agent) round(ctx context.Context, now time.Time) {
	batch := &pb.MetricBatch{
		Host:            a.info,
		TimestampMs:     now.UnixMilli(),
		Samples:         a.hostC.Collect(now),
		IntervalSeconds: uint32(a.cfg.Interval / time.Second),
	}
	a.info.MemTotalBytes = a.hostC.LastMem().Total

	if a.cfg.TopProcesses > 0 && now.Sub(a.lastProc) >= a.cfg.ProcessInterval {
		procs, err := a.procC.Collect(now, a.info.MemTotalBytes)
		if err != nil {
			a.log.Warn("process scan failed", "err", err)
		}
		batch.Processes = procs
		a.lastProc = now
	}

	if err := a.shipper.Enqueue(batch); err != nil {
		a.log.Error("enqueue", "err", err)
		return
	}
	// Bound the flush so a slow server can't delay the next round.
	flushCtx, cancel := context.WithTimeout(ctx, a.cfg.Interval)
	defer cancel()
	if _, err := a.shipper.Flush(flushCtx); err != nil {
		a.log.Warn("send failed, will retry", "err", err, "pending", a.shipper.Pending(), "dropped", a.shipper.Dropped())
	}
}

func (a *agent) hostInfo(fs *procfs.FS) *pb.HostInfo {
	hostname := a.cfg.Hostname
	if hostname == "" {
		hostname, _ = os.Hostname()
	}
	st := a.hostC.LastStat()
	machineID := host.MachineID(fs)
	if machineID == "" {
		machineID = "hostname:" + hostname // fallback: no machine-id file
	}
	return &pb.HostInfo{
		Hostname:      hostname,
		MachineId:     machineID,
		Os:            runtime.GOOS,
		Kernel:        host.KernelRelease(fs),
		Arch:          runtime.GOARCH,
		AgentVersion:  version.Version,
		CpuCores:      uint32(st.NumCPU),
		MemTotalBytes: a.hostC.LastMem().Total,
		BootTimeUnix:  st.BootTime,
	}
}
