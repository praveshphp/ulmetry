package logs

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// Limits for file tailing.
const (
	maxLineBytes    = 16 << 10        // longer lines are cut (the rest is skipped)
	maxReadPerPoll  = 1 << 20         // read at most 1 MB per file per poll
	multilineWait   = time.Second     // flush a pending multi-line entry after this pause
	partialLineWait = 5 * time.Second // ship a line with no trailing newline after this pause
	globInterval    = 10 * time.Second
)

// FileConfig is one `logs.files` entry of the agent config.
type FileConfig struct {
	Path    string `yaml:"path"`    // file path or glob, e.g. /var/log/nginx/*.log
	Service string `yaml:"service"` // label; defaults to the file name
	Parser  string `yaml:"parser"`  // auto (default), access, php, json, plain
}

// Tailer follows log files by polling: every Poll it checks each file's
// identity and size, reads what was appended, and handles rotation
// (rename + new file) and truncation (copytruncate).
// It is used from one goroutine only.
type Tailer struct {
	cfgs      []FileConfig
	pos       *Positions
	log       *slog.Logger
	files     map[string]*tailedFile
	lastGlob  time.Time
	startedAt time.Time
	buf       []byte
}

type tailedFile struct {
	cfg     FileConfig
	path    string
	f       *os.File
	info    os.FileInfo // of the open file
	offset  int64
	partial []byte // bytes after the last newline
	skip    bool   // inside an over-long line: drop bytes until newline

	pending  *pb.LogEntry // multi-line entry being assembled
	lastData time.Time
}

// NewTailer creates a tailer for cfgs, resuming from pos.
func NewTailer(cfgs []FileConfig, pos *Positions, log *slog.Logger) *Tailer {
	return &Tailer{cfgs: cfgs, pos: pos, log: log, files: map[string]*tailedFile{}, startedAt: time.Now(), buf: make([]byte, 64<<10)}
}

// Poll reads new lines from every file and returns the finished entries.
func (t *Tailer) Poll(now time.Time) []*pb.LogEntry {
	if now.Sub(t.lastGlob) >= globInterval {
		t.discover(now)
		t.lastGlob = now
	}
	var out []*pb.LogEntry
	for _, tf := range t.files {
		out = t.pollFile(tf, now, out)
	}
	return out
}

// discover expands globs and starts tailing files not seen before.
func (t *Tailer) discover(now time.Time) {
	for _, c := range t.cfgs {
		matches, err := filepath.Glob(c.Path)
		if err != nil {
			continue
		}
		for _, path := range matches {
			if _, ok := t.files[path]; ok {
				continue
			}
			// Files present when the agent starts are tailed from the end
			// (we don't ship years of history); files that appear later are
			// read from the start. A saved position always wins.
			fromStart := now.Sub(t.startedAt) > globInterval
			tf, err := t.open(c, path, fromStart)
			if err != nil {
				t.log.Debug("open log file", "path", path, "err", err)
				continue
			}
			t.files[path] = tf
		}
	}
}

func (t *Tailer) open(c FileConfig, path string, fromStart bool) (*tailedFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		f.Close()
		return nil, errors.New("not a regular file")
	}
	tf := &tailedFile{cfg: c, path: path, f: f, info: info}
	if c.Service == "" {
		tf.cfg.Service = filepath.Base(path)
	}
	switch saved, ok := t.pos.file(path); {
	case ok && saved.ID == fileID(info) && saved.Offset <= info.Size():
		tf.offset = saved.Offset // resume
	case ok:
		tf.offset = 0 // same name, different (rotated) or truncated file
	case !fromStart:
		tf.offset = info.Size()
	}
	t.log.Info("tailing log file", "path", path, "offset", tf.offset)
	return tf, nil
}

func (t *Tailer) pollFile(tf *tailedFile, now time.Time, out []*pb.LogEntry) []*pb.LogEntry {
	cur, err := os.Stat(tf.path)
	switch {
	case err != nil:
		// The file was moved away (rotation in progress): keep draining
		// the open handle; pick up the new file once it appears.
		out = t.read(tf, now, out)
	case !os.SameFile(tf.info, cur):
		// Rotated: finish the old file, then switch to the new one.
		out = t.read(tf, now, out)
		out = t.flushPartial(tf, out)
		tf.f.Close()
		if f, err := os.Open(tf.path); err == nil {
			info, _ := f.Stat()
			tf.f, tf.info, tf.offset = f, info, 0
			t.log.Info("log file rotated", "path", tf.path)
		}
		out = t.read(tf, now, out)
	case cur.Size() < tf.offset:
		// Truncated in place (copytruncate): start over from the top.
		t.log.Info("log file truncated", "path", tf.path)
		tf.offset, tf.partial, tf.skip = 0, tf.partial[:0], false
		out = t.read(tf, now, out)
	default:
		out = t.read(tf, now, out)
	}

	// Ship stragglers: a line without a trailing newline, and a multi-line
	// entry whose continuation lines have stopped.
	if len(tf.partial) > 0 && now.Sub(tf.lastData) >= partialLineWait {
		out = t.flushPartial(tf, out)
	}
	if tf.pending != nil && now.Sub(tf.lastData) >= multilineWait {
		out = append(out, tf.pending)
		tf.pending = nil
	}
	t.pos.setFile(tf.path, FilePos{ID: fileID(tf.info), Offset: tf.offset})
	return out
}

// read consumes new bytes from the open file and emits complete lines.
func (t *Tailer) read(tf *tailedFile, now time.Time, out []*pb.LogEntry) []*pb.LogEntry {
	readTotal := 0
	for readTotal < maxReadPerPoll {
		n, err := tf.f.ReadAt(t.buf, tf.offset)
		if n > 0 {
			tf.offset += int64(n)
			readTotal += n
			tf.lastData = now
			out = t.consume(tf, t.buf[:n], now, out)
		}
		if err == io.EOF || n == 0 {
			break
		}
		if err != nil {
			t.log.Warn("read log file", "path", tf.path, "err", err)
			break
		}
	}
	return out
}

// consume splits data into lines, carrying an unfinished last line over.
func (t *Tailer) consume(tf *tailedFile, data []byte, now time.Time, out []*pb.LogEntry) []*pb.LogEntry {
	for len(data) > 0 {
		nl := bytes.IndexByte(data, '\n')
		if nl < 0 {
			if !tf.skip {
				room := maxLineBytes - len(tf.partial)
				if len(data) > room {
					tf.partial = append(tf.partial, data[:room]...)
					tf.skip = true // drop the rest of this over-long line
				} else {
					tf.partial = append(tf.partial, data...)
				}
			}
			return out
		}
		chunk := data[:nl]
		data = data[nl+1:]
		if tf.skip {
			tf.skip = false
			out = t.emitLine(tf, tf.partial, now, out)
			tf.partial = tf.partial[:0]
			continue
		}
		line := chunk
		if len(tf.partial) > 0 {
			tf.partial = append(tf.partial, chunk...)
			line = tf.partial
		}
		if len(line) > maxLineBytes {
			line = line[:maxLineBytes]
		}
		out = t.emitLine(tf, line, now, out)
		tf.partial = tf.partial[:0]
	}
	return out
}

func (t *Tailer) flushPartial(tf *tailedFile, out []*pb.LogEntry) []*pb.LogEntry {
	if len(tf.partial) > 0 {
		out = t.emitLine(tf, tf.partial, tf.lastData, out)
		tf.partial, tf.skip = tf.partial[:0], false
	}
	if tf.pending != nil {
		out = append(out, tf.pending)
		tf.pending = nil
	}
	return out
}

// emitLine parses one line; for multi-line formats it either starts a new
// entry (emitting the previous one) or extends the pending entry.
func (t *Tailer) emitLine(tf *tailedFile, line []byte, now time.Time, out []*pb.LogEntry) []*pb.LogEntry {
	line = bytes.TrimRight(line, "\r")
	if len(bytes.TrimSpace(line)) == 0 {
		return out
	}
	if tf.pending != nil && !startsEntry(tf.cfg.Parser, line) {
		if len(tf.pending.Message) < maxLineBytes {
			tf.pending.Message += "\n" + string(line)
			if len(tf.pending.Message) > maxLineBytes {
				tf.pending.Message = tf.pending.Message[:maxLineBytes]
			}
		}
		return out
	}
	if tf.pending != nil {
		out = append(out, tf.pending)
		tf.pending = nil
	}
	e := toEntry(parseLine(tf.cfg.Parser, line), tf.path, tf.cfg.Service, now)
	if tf.cfg.Parser == ParserPHP {
		tf.pending = e // wait for possible stack trace lines
		return out
	}
	return append(out, e)
}

func toEntry(p parsed, source, service string, now time.Time) *pb.LogEntry {
	ts := p.ts
	if ts.IsZero() {
		ts = now
	}
	return &pb.LogEntry{TimestampNs: ts.UnixNano(), Source: source, Service: service, Level: p.level, Message: p.msg, Fields: p.fields}
}

// Close closes all open files.
func (t *Tailer) Close() {
	for _, tf := range t.files {
		tf.f.Close()
	}
}
