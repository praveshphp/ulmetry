// Package backup makes and restores whole-server backups: one .tar.zst
// file holding the config database, the secret key and every org's
// metrics, logs and traces.
//
// A backup is taken while the server runs. Each store first writes a
// consistent snapshot into a staging folder inside the data directory
// (hard links where possible, so this is quick and uses little space);
// the staging folder is then packed into the archive and removed.
package backup

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/praveshphp/ulmetry/internal/store/snap"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
	"github.com/praveshphp/ulmetry/internal/version"
)

// OrgStore is a per-org store that can snapshot itself into a folder.
type OrgStore interface {
	Snapshot(orgID int64, dst string) error
}

// Sources are the stores a backup reads.
type Sources struct {
	DataDir string
	SQL     *sqlstore.Store
	Metrics OrgStore // writes <dst>/tsdb, tsdb-1m, tsdb-1h
	Logs    OrgStore // writes <dst> (= orgs/<id>/logs)
	Traces  OrgStore // writes <dst> (= orgs/<id>/traces)
}

// Manifest is stored as the first archive entry.
type Manifest struct {
	Format  int       `json:"format"`
	Created time.Time `json:"created"`
	Version string    `json:"server_version"`
	Orgs    []int64   `json:"orgs"`
}

const (
	manifestName = "ulmetry-backup.json"
	filePrefix   = "ulmetry-backup-"
	fileSuffix   = ".tar.zst"
)

// Info describes one backup file.
type Info struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	Created time.Time `json:"created"`
}

// Create writes a backup of everything in src into dir and returns it.
func Create(ctx context.Context, src Sources, dir string) (Info, error) {
	now := time.Now().UTC()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return Info{}, err
	}
	staging := filepath.Join(src.DataDir, ".backup-staging-"+strconv.FormatInt(now.UnixNano(), 36))
	defer os.RemoveAll(staging)
	man, err := stage(ctx, src, staging, now)
	if err != nil {
		return Info{}, err
	}
	name := filePrefix + now.Format("20060102-150405") + fileSuffix
	final := filepath.Join(dir, name)
	if err := pack(ctx, staging, man, final+".tmp"); err != nil {
		os.Remove(final + ".tmp")
		return Info{}, err
	}
	if err := os.Rename(final+".tmp", final); err != nil {
		return Info{}, err
	}
	st, err := os.Stat(final)
	if err != nil {
		return Info{}, err
	}
	return Info{Name: name, Size: st.Size(), Created: now}, nil
}

// stage writes every store's snapshot into staging.
func stage(ctx context.Context, src Sources, staging string, now time.Time) (Manifest, error) {
	man := Manifest{Format: 1, Created: now, Version: version.Version}
	if err := os.MkdirAll(staging, 0o750); err != nil {
		return man, err
	}
	if err := src.SQL.BackupTo(ctx, filepath.Join(staging, "config.db")); err != nil {
		return man, err
	}
	// Without the secret key, saved alert channels can't be decrypted.
	if err := snap.CopyFile(filepath.Join(src.DataDir, "secret.key"), filepath.Join(staging, "secret.key")); err != nil && !os.IsNotExist(err) {
		return man, err
	}
	orgs, err := orgIDs(src.DataDir)
	if err != nil {
		return man, err
	}
	for _, org := range orgs {
		if err := ctx.Err(); err != nil {
			return man, err
		}
		dst := filepath.Join(staging, "orgs", strconv.FormatInt(org, 10))
		if err := os.MkdirAll(dst, 0o750); err != nil {
			return man, err
		}
		if err := src.Metrics.Snapshot(org, dst); err != nil {
			return man, fmt.Errorf("org %d metrics: %w", org, err)
		}
		if err := src.Logs.Snapshot(org, filepath.Join(dst, "logs")); err != nil {
			return man, fmt.Errorf("org %d logs: %w", org, err)
		}
		if err := src.Traces.Snapshot(org, filepath.Join(dst, "traces")); err != nil {
			return man, fmt.Errorf("org %d traces: %w", org, err)
		}
		man.Orgs = append(man.Orgs, org)
	}
	return man, nil
}

// orgIDs lists the numeric folders under <data>/orgs.
func orgIDs(dataDir string) ([]int64, error) {
	ents, err := os.ReadDir(filepath.Join(dataDir, "orgs"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, e := range ents {
		if id, err := strconv.ParseInt(e.Name(), 10, 64); err == nil && e.IsDir() && id > 0 {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

// pack writes the manifest and the staging tree into a zstd-compressed tar.
func pack(ctx context.Context, staging string, man Manifest, path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // backups hold secrets
	if err != nil {
		return err
	}
	defer f.Close()
	zw, err := zstd.NewWriter(f, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return err
	}
	tw := tar.NewWriter(zw)
	mb, _ := json.MarshalIndent(man, "", "  ")
	if err := tw.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Size: int64(len(mb)), ModTime: man.Created}); err != nil {
		return err
	}
	if _, err := tw.Write(mb); err != nil {
		return err
	}
	err = filepath.WalkDir(staging, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(staging, p)
		if err != nil || rel == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if d.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		// CopyN: a hard-linked segment may grow while we read it; the
		// archive takes exactly the size recorded in the header.
		_, err = io.CopyN(tw, in, hdr.Size)
		return err
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return f.Sync()
}

// Restore unpacks a backup into dataDir, which must be missing or empty.
func Restore(archive, dataDir string) (Manifest, error) {
	var man Manifest
	if ents, err := os.ReadDir(dataDir); err == nil && len(ents) > 0 {
		return man, fmt.Errorf("%s is not empty: restore into a new folder", dataDir)
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return man, err
	}
	f, err := os.Open(archive)
	if err != nil {
		return man, err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return man, err
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	for first := true; ; first = false {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return man, fmt.Errorf("read backup: %w", err)
		}
		if first {
			if hdr.Name != manifestName {
				return man, errors.New("not an Ulmetry backup (no manifest)")
			}
			if err := json.NewDecoder(tr).Decode(&man); err != nil {
				return man, fmt.Errorf("read manifest: %w", err)
			}
			continue
		}
		// Never write outside dataDir, whatever the archive says.
		name := filepath.FromSlash(strings.TrimSuffix(hdr.Name, "/"))
		if !filepath.IsLocal(name) {
			return man, fmt.Errorf("unsafe path in backup: %q", hdr.Name)
		}
		dst := filepath.Join(dataDir, name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o750); err != nil {
				return man, err
			}
		case tar.TypeReg:
			if err := writeFile(dst, tr, hdr.Size); err != nil {
				return man, err
			}
		}
	}
	if man.Format == 0 {
		return man, errors.New("not an Ulmetry backup (empty)")
	}
	return man, nil
}

func writeFile(dst string, r io.Reader, size int64) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(out, r, size); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// List returns the backups in dir, newest first.
func List(dir string) ([]Info, error) {
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Info
	for _, e := range ents {
		n := e.Name()
		if !strings.HasPrefix(n, filePrefix) || !strings.HasSuffix(n, fileSuffix) {
			continue
		}
		st, err := e.Info()
		if err != nil {
			continue
		}
		created, _ := time.Parse("20060102-150405", strings.TrimSuffix(strings.TrimPrefix(n, filePrefix), fileSuffix))
		out = append(out, Info{Name: n, Size: st.Size(), Created: created})
	}
	slices.SortFunc(out, func(a, b Info) int { return strings.Compare(b.Name, a.Name) }) // names sort by time
	return out, nil
}

// Prune deletes all but the newest keep backups in dir.
func Prune(dir string, keep int) error {
	list, err := List(dir)
	if err != nil || keep <= 0 || len(list) <= keep {
		return err
	}
	var errs []error
	for _, b := range list[keep:] {
		errs = append(errs, os.Remove(filepath.Join(dir, b.Name)))
	}
	return errors.Join(errs...)
}

// Service runs scheduled backups and "back up now" requests, one at a time.
type Service struct {
	Src   Sources
	Dir   string        // where backups go ("" = backups disabled)
	Every time.Duration // 0 = only on request
	Keep  int
	Log   *slog.Logger

	running sync.Mutex
	mu      sync.Mutex
	last    Status
}

// Status is the outcome of the latest backup run.
type Status struct {
	At       time.Time `json:"at"`
	Took     float64   `json:"took_seconds"`
	Error    string    `json:"error,omitempty"`
	Latest   *Info     `json:"latest,omitempty"`
	Running  bool      `json:"running"`
	Enabled  bool      `json:"enabled"`
	Schedule string    `json:"schedule,omitempty"`
}

// ErrBusy is returned when a backup is already running.
var ErrBusy = errors.New("a backup is already running")

// ErrDisabled is returned when no backup folder is configured.
var ErrDisabled = errors.New("backups are off: start the server with -backup-dir")

// Now takes a backup immediately.
func (s *Service) Now(ctx context.Context) (Info, error) {
	if s.Dir == "" {
		return Info{}, ErrDisabled
	}
	if !s.running.TryLock() {
		return Info{}, ErrBusy
	}
	defer s.running.Unlock()
	s.setRunning(true)
	start := time.Now()
	info, err := Create(ctx, s.Src, s.Dir)
	if err == nil {
		err = Prune(s.Dir, s.Keep)
	}
	s.mu.Lock()
	s.last.At, s.last.Took, s.last.Running = start, time.Since(start).Seconds(), false
	s.last.Error = ""
	if err != nil {
		s.last.Error = err.Error()
		s.Log.Error("backup failed", "err", err)
	} else {
		s.last.Latest = &info
		s.Log.Info("backup written", "file", info.Name, "bytes", info.Size, "took", time.Since(start).Round(time.Millisecond))
	}
	s.mu.Unlock()
	return info, err
}

func (s *Service) setRunning(v bool) {
	s.mu.Lock()
	s.last.Running = v
	s.mu.Unlock()
}

// Status returns the latest run's outcome.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.last
	st.Enabled = s.Dir != ""
	if s.Every > 0 {
		st.Schedule = "every " + s.Every.String()
	}
	if st.Latest == nil && s.Dir != "" {
		if list, _ := List(s.Dir); len(list) > 0 {
			st.Latest = &list[0]
		}
	}
	return st
}

// Run takes a backup every s.Every until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	if s.Dir == "" || s.Every <= 0 {
		return
	}
	t := time.NewTicker(s.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Now(ctx)
		}
	}
}
