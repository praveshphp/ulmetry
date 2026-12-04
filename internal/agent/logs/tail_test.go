package logs

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

var quiet = slog.New(slog.DiscardHandler)

func appendFile(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(s)
	f.Close()
}

func msgs(es []*pb.LogEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Message
	}
	return out
}

// newTestTailer starts a tailer that treats files as "new" (read from the
// start), by pretending the agent started long ago.
func newTestTailer(t *testing.T, cfg FileConfig, pos *Positions) (*Tailer, time.Time) {
	tl := NewTailer([]FileConfig{cfg}, pos, quiet)
	tl.startedAt = time.Now().Add(-time.Hour)
	t.Cleanup(tl.Close)
	return tl, time.Now()
}

func TestTailAppendsAndPartialLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	appendFile(t, path, "one\ntwo\nthr")
	tl, now := newTestTailer(t, FileConfig{Path: filepath.Join(dir, "*.log")}, LoadPositions(""))

	got := msgs(tl.Poll(now))
	if strings.Join(got, ",") != "one,two" {
		t.Fatalf("first poll = %v", got)
	}
	appendFile(t, path, "ee\nfour\n")
	if got = msgs(tl.Poll(now.Add(time.Second))); strings.Join(got, ",") != "three,four" {
		t.Fatalf("second poll = %v", got)
	}
	// A line without newline is shipped after a pause.
	appendFile(t, path, "no newline")
	if got = msgs(tl.Poll(now.Add(2 * time.Second))); len(got) != 0 {
		t.Fatalf("partial line shipped early: %v", got)
	}
	if got = msgs(tl.Poll(now.Add(10 * time.Second))); strings.Join(got, ",") != "no newline" {
		t.Fatalf("partial after pause = %v", got)
	}
}

func TestTailRotationRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	appendFile(t, path, "a\n")
	tl, now := newTestTailer(t, FileConfig{Path: path}, LoadPositions(""))
	tl.Poll(now)

	appendFile(t, path, "b\n") // written just before rotation
	tf := tl.files[path]
	tf.f.Close() // Windows can't rename open files; reopen after rename below
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	tf.f, _ = os.Open(path + ".1")
	appendFile(t, path, "c\n") // the new file
	got := msgs(tl.Poll(now.Add(time.Second)))
	if strings.Join(got, ",") != "b,c" {
		t.Errorf("after rotation = %v, want b,c (nothing lost or repeated)", got)
	}
}

func TestTailTruncation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	appendFile(t, path, "old line one\nold line two\n")
	tl, now := newTestTailer(t, FileConfig{Path: path}, LoadPositions(""))
	tl.Poll(now)
	os.WriteFile(path, []byte("new\n"), 0o644) // copytruncate
	if got := msgs(tl.Poll(now.Add(time.Second))); strings.Join(got, ",") != "new" {
		t.Errorf("after truncate = %v", got)
	}
}

func TestTailResumesFromSavedPosition(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	posPath := filepath.Join(dir, "positions.json")
	appendFile(t, path, "a\nb\n")
	pos := LoadPositions(posPath)
	tl, now := newTestTailer(t, FileConfig{Path: path}, pos)
	tl.Poll(now)
	if err := pos.Save(); err != nil {
		t.Fatal(err)
	}
	tl.Close()

	appendFile(t, path, "c\n") // written while the agent was down
	tl2 := NewTailer([]FileConfig{{Path: path}}, LoadPositions(posPath), quiet)
	defer tl2.Close()
	if got := msgs(tl2.Poll(time.Now())); strings.Join(got, ",") != "c" {
		t.Errorf("after restart = %v, want just c", got)
	}
}

func TestTailExistingFileStartsAtEnd(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	appendFile(t, path, "history\n")
	tl := NewTailer([]FileConfig{{Path: path}}, LoadPositions(""), quiet) // fresh agent start
	defer tl.Close()
	now := time.Now()
	if got := tl.Poll(now); len(got) != 0 {
		t.Errorf("shipped old history: %v", msgs(got))
	}
	appendFile(t, path, "new\n")
	if got := msgs(tl.Poll(now.Add(time.Second))); strings.Join(got, ",") != "new" {
		t.Errorf("got %v", got)
	}
}

func TestTailPHPMultiline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "php_errors.log")
	appendFile(t, path, "[04-Dec-2026 10:00:00 UTC] PHP Fatal error:  Uncaught Exception: boom in /a.php:3\n"+
		"Stack trace:\n#0 /a.php(10): f()\n#1 {main}\n"+
		"[04-Dec-2026 10:00:01 UTC] PHP Warning:  oops in /b.php on line 2\n")
	tl, now := newTestTailer(t, FileConfig{Path: path, Parser: ParserPHP}, LoadPositions(""))
	got := tl.Poll(now)
	if len(got) != 1 || !strings.Contains(got[0].Message, "#1 {main}") || got[0].Level != "error" {
		t.Fatalf("first poll = %q", msgs(got))
	}
	// The warning is held until it's clear no stack trace follows.
	got = tl.Poll(now.Add(2 * time.Second))
	if len(got) != 1 || got[0].Level != "warn" {
		t.Fatalf("second poll = %q", msgs(got))
	}
}

func TestTailLongLineIsCut(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	appendFile(t, path, strings.Repeat("x", 100<<10)+"\nshort\n")
	tl, now := newTestTailer(t, FileConfig{Path: path}, LoadPositions(""))
	got := tl.Poll(now)
	if len(got) != 2 || len(got[0].Message) != maxLineBytes || got[1].Message != "short" {
		t.Errorf("got %d entries, first %d bytes", len(got), len(got[0].Message))
	}
}
