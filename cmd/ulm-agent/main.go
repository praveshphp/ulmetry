// Command ulm-agent collects host metrics from /proc and logs from files
// and Docker containers, and ships them to ulm-server.
//
//	ulm-agent -config /etc/ulmetry/agent.yaml
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	// Embeds the IANA time zone database (~450 KB), so PHP log timestamps
	// like "Europe/Berlin" parse even on minimal hosts without tzdata.
	_ "time/tzdata"

	"github.com/praveshphp/ulmetry/internal/agent/apm"
	"github.com/praveshphp/ulmetry/internal/agent/config"
	"github.com/praveshphp/ulmetry/internal/agent/containers"
	"github.com/praveshphp/ulmetry/internal/agent/diskqueue"
	"github.com/praveshphp/ulmetry/internal/agent/dockerapi"
	"github.com/praveshphp/ulmetry/internal/agent/host"
	"github.com/praveshphp/ulmetry/internal/agent/localcheck"
	"github.com/praveshphp/ulmetry/internal/agent/logs"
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
	base, err := config.Load(*configPath)
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(1)
	}

	// Keep the agent small: a soft memory limit makes the GC work harder
	// before the heap grows past it. Respect GOMEMLIMIT if the user set one.
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(12 << 20)
	}

	// ctx is cancelled on Ctrl+C or `systemctl stop` (SIGTERM).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Each round runs the agent with the local file plus the remote config
	// from the server. When the server announces a new remote config, the
	// round ends gracefully (last batches sent or spilled) and the next one
	// starts with the new settings; the process keeps running.
	remotePath := filepath.Join(base.StateDir, "remote-config.json")
	remote := loadRemote(remotePath)
	for {
		cfg, err := config.Load(*configPath) // fresh copy each round
		if err != nil {
			log.Error("config", "err", err)
			os.Exit(1)
		}
		if err := config.ApplyRemote(&cfg, remote.Org, remote.Host); err != nil {
			log.Warn("ignoring remote config", "err", err)
			cfg, _ = config.Load(*configPath)
			remote = ship.RemoteConfig{}
		}
		next, err := runRound(ctx, cfg, remote, log)
		if err != nil {
			log.Error("agent stopped", "err", err)
			os.Exit(1)
		}
		if ctx.Err() != nil || next == nil {
			return
		}
		remote = *next
		if err := saveRemote(remotePath, remote); err != nil {
			log.Warn("remote config not saved (applies until restart)", "err", err)
		}
		log.Info("remote config changed: restarting collectors", "version", remote.Version)
	}
}

// runRound runs the agent until ctx ends (returns nil) or a new remote
// config has been fetched and validated (returns it).
func runRound(ctx context.Context, cfg config.Config, current ship.RemoteConfig, log *slog.Logger) (*ship.RemoteConfig, error) {
	roundCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu       sync.Mutex
		next     *ship.RemoteConfig
		fetching bool
		rejected uint64 // a version that failed validation: don't refetch it
	)
	onConfig := func(sh *ship.Shipper, hostID int64, version uint64) {
		mu.Lock()
		defer mu.Unlock()
		if version == current.Version || version == rejected || fetching || next != nil {
			return
		}
		fetching = true
		go func() { // never block the shipping goroutine on a fetch
			rc, err := sh.FetchConfig(roundCtx, hostID)
			mu.Lock()
			defer mu.Unlock()
			fetching = false
			if err != nil {
				log.Warn("remote config", "err", err)
				return
			}
			err = config.ValidateRemote(rc.Org)
			if err == nil {
				err = config.ValidateRemote(rc.Host)
			}
			if err != nil {
				log.Warn("remote config rejected", "version", rc.Version, "err", err)
				rejected = version
				return
			}
			next = &rc
			cancel() // end this round; main starts the next with rc
		}()
	}
	if err := run(roundCtx, cfg, current.Version, onConfig, log); err != nil {
		return nil, err
	}
	mu.Lock()
	defer mu.Unlock()
	return next, nil
}

func loadRemote(path string) ship.RemoteConfig {
	var rc ship.RemoteConfig
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &rc) // unreadable: start without remote config
	}
	return rc
}

func saveRemote(path string, rc ship.RemoteConfig) error {
	b, _ := json.Marshal(rc)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// agent bundles the metrics collectors and shared host info.
type agent struct {
	cfg      config.Config
	log      *slog.Logger
	hostC    *host.Collector
	procC    *proc.Collector
	shipper  *ship.Shipper
	lastProc time.Time
	seq      uint64

	// Optional collectors (nil when not configured).
	dockerAPI *dockerapi.Client
	contC     *containers.Collector
	apmAgg    *apm.Aggregator
	checks    *localcheck.Runner

	infoMu sync.Mutex // guards info: read by the log collector goroutine
	info   *pb.HostInfo
}

// sink adapts the shipper to the log collector's interface.
type sink struct{ s *ship.Shipper }

func (k sink) EnqueueLogs(b *pb.LogBatch) error { return k.s.Enqueue(ship.LogsPath, b) }

// run runs one round of the agent until ctx ends. remoteVersion is reported
// to the server; onConfig hears the server's expected version.
func run(ctx context.Context, cfg config.Config, remoteVersion uint64, onConfig func(*ship.Shipper, int64, uint64), log *slog.Logger) error {
	// The spill queue is optional: without a writable state dir the agent
	// still runs, keeping only the in-memory buffer.
	var spill *diskqueue.Queue
	if err := os.MkdirAll(cfg.StateDir, 0o750); err != nil {
		log.Warn("state dir unavailable: no disk buffer, log positions not saved", "dir", cfg.StateDir, "err", err)
	} else if spill, err = diskqueue.Open(filepath.Join(cfg.StateDir, "spill"), cfg.SpillMaxBytes); err != nil {
		log.Warn("disk buffer unavailable", "err", err)
		spill = nil
	}
	if spill != nil {
		defer spill.Close()
	}
	shipper, err := ship.New(cfg.Server, cfg.APIKey, cfg.BufferMaxBytes, spill, log)
	if err != nil {
		return err
	}
	if onConfig != nil {
		shipper.OnConfig = func(hostID int64, v uint64) { onConfig(shipper, hostID, v) }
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
	now := time.Now()
	a.hostC.Collect(now) // prime counters so the first round has rates
	if cfg.TopProcesses > 0 {
		if _, err := a.procC.Collect(now, 0); err != nil {
			log.Warn("process scan failed", "err", err)
		}
	}
	a.info = a.buildHostInfo(hostFS)
	a.info.ConfigVersion = remoteVersion
	if cfg.DockerEnabled() {
		a.dockerAPI = dockerapi.New(cfg.Logs.Docker.Socket)
		a.contC = containers.New(a.dockerAPI, log)
	}
	if cfg.APM.IsEnabled() {
		a.apmAgg = apm.New(cfg.APM)
	}
	log.Info("ulm-agent started", "version", version.Version, "server", cfg.Server,
		"host", a.info.Hostname, "interval", cfg.Interval, "log_files", len(cfg.Logs.Files), "docker", cfg.DockerEnabled())

	// The shipper outlives the collectors: on shutdown the collectors send
	// their last batches first, then the shipper spills what's unsent.
	shipCtx, stopShip := context.WithCancel(context.Background())
	var shipWG sync.WaitGroup
	shipWG.Add(1)
	go func() {
		defer shipWG.Done()
		shipper.Run(shipCtx)
	}()
	defer func() {
		stopShip()
		shipWG.Wait()
	}()

	var wg sync.WaitGroup
	if len(cfg.Checks) > 0 {
		a.checks = localcheck.NewRunner(cfg.Checks)
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.checks.Run(ctx)
		}()
	}
	if lc := a.logCollector(ctx, log); lc != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lc.Run(ctx)
		}()
	}
	a.metricsLoop(ctx, now)
	wg.Wait()
	log.Info("shutting down")
	return nil
}

// logCollector builds the log pipeline, or returns nil when no logs are
// configured. Docker followers start here, tied to ctx.
func (a *agent) logCollector(ctx context.Context, log *slog.Logger) *logs.Collector {
	pos := logs.LoadPositions(filepath.Join(a.cfg.StateDir, "positions.json"))
	lc := &logs.Collector{Pos: pos, Sink: sink{a.shipper}, Host: a.hostInfo, Log: log}
	if a.apmAgg != nil {
		lc.APM = a.apmAgg // access-log lines also become request metrics
	}
	if len(a.cfg.Logs.Files) > 0 {
		lc.Tailer = logs.NewTailer(a.cfg.Logs.Files, pos, log)
	}
	if a.dockerAPI != nil {
		lc.Docker = logs.NewDocker(a.dockerAPI, pos, log)
		go lc.Docker.Run(ctx)
	}
	if lc.Tailer == nil && lc.Docker == nil {
		return nil
	}
	return lc
}

// metricsLoop collects host metrics every interval until ctx ends.
func (a *agent) metricsLoop(ctx context.Context, start time.Time) {
	// Align rounds to wall-clock multiples of the interval (…:00, :10, :20)
	// so charts from different hosts line up.
	wait := time.Until(start.Truncate(a.cfg.Interval).Add(a.cfg.Interval))
	select {
	case <-ctx.Done():
		return
	case <-time.After(wait):
	}
	ticker := time.NewTicker(a.cfg.Interval)
	defer ticker.Stop()
	a.round(time.Now())
	for {
		// select blocks until one of the channels is ready.
		select {
		case <-ctx.Done():
			return
		case t := <-ticker.C:
			a.round(t)
		}
	}
}

// round collects one metrics batch and queues it for the shipper.
func (a *agent) round(now time.Time) {
	samples := a.hostC.Collect(now)
	a.infoMu.Lock()
	a.info.MemTotalBytes = a.hostC.LastMem().Total
	a.infoMu.Unlock()

	a.seq++
	batch := &pb.MetricBatch{
		Host:            a.hostInfo(),
		TimestampMs:     now.UnixMilli(),
		Samples:         samples,
		IntervalSeconds: uint32(a.cfg.Interval / time.Second),
		Seq:             a.seq,
	}
	if a.cfg.TopProcesses > 0 && now.Sub(a.lastProc) >= a.cfg.ProcessInterval {
		procs, err := a.procC.Collect(now, batch.Host.MemTotalBytes)
		if err != nil {
			a.log.Warn("process scan failed", "err", err)
		}
		batch.Processes = procs
		a.lastProc = now
	}
	a.addOptional(batch, now)
	if err := a.shipper.Enqueue(ship.MetricsPath, batch); err != nil {
		a.log.Error("enqueue metrics", "err", err)
	}
}

// hostInfo returns a fresh copy of the host info, safe to hand to another
// goroutine (protobuf messages must not be copied by value).
func (a *agent) hostInfo() *pb.HostInfo {
	a.infoMu.Lock()
	defer a.infoMu.Unlock()
	i := a.info
	return &pb.HostInfo{
		Hostname: i.Hostname, MachineId: i.MachineId, Os: i.Os, Kernel: i.Kernel, Arch: i.Arch,
		AgentVersion: i.AgentVersion, CpuCores: i.CpuCores, MemTotalBytes: i.MemTotalBytes, BootTimeUnix: i.BootTimeUnix,
		ConfigVersion: i.ConfigVersion,
	}
}

func (a *agent) buildHostInfo(fs *procfs.FS) *pb.HostInfo {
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

// addOptional adds container, APM and local-check data to a batch.
func (a *agent) addOptional(batch *pb.MetricBatch, now time.Time) {
	if a.contC != nil {
		batch.Docker = true
		// Bound the wait so a slow Docker daemon can't stall host metrics.
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		samples, snaps, err := a.contC.Collect(ctx, now)
		cancel()
		if err != nil {
			a.log.Debug("docker metrics", "err", err)
		}
		batch.Samples = append(batch.Samples, samples...)
		batch.Containers = snaps
	}
	if a.apmAgg != nil {
		batch.Samples = append(batch.Samples, a.apmAgg.Samples()...)
	}
	if a.checks != nil {
		results, samples := a.checks.Take()
		batch.Checks = results
		batch.Samples = append(batch.Samples, samples...)
	}
}
