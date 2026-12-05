package logs

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/agent/dockerapi"
)

// frame builds one multiplexed Docker log frame.
func frame(stream byte, payload string) []byte {
	var b bytes.Buffer
	hdr := [8]byte{stream}
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(payload)))
	b.Write(hdr[:])
	b.WriteString(payload)
	return b.Bytes()
}

func TestReadMultiplexedSplitsLinesAcrossFrames(t *testing.T) {
	var stream bytes.Buffer
	stream.Write(frame(1, "2026-12-04T10:00:00.000000001Z hello wor"))
	stream.Write(frame(2, "2026-12-04T10:00:00.5Z stderr line\n"))
	stream.Write(frame(1, "ld\n2026-12-04T10:00:01Z second\n"))
	var got []string
	readMultiplexed(&stream, func(l []byte) { got = append(got, string(l)) })
	want := []string{
		"2026-12-04T10:00:00.5Z stderr line",
		"2026-12-04T10:00:00.000000001Z hello world",
		"2026-12-04T10:00:01Z second",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q", got)
	}
	ts, rest := splitDockerTimestamp([]byte(want[1]))
	if ts != time.Date(2026, 12, 4, 10, 0, 0, 1, time.UTC).UnixNano() || string(rest) != "hello world" {
		t.Errorf("timestamp split = %d %q", ts, rest)
	}
}

// TestDockerFollowsContainers runs a fake Docker API on a Unix socket.
func TestDockerFollowsContainers(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/containers/json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"Id":"abc123def456","Names":["/shop-web-1"],"Labels":{"com.docker.compose.service":"web"},"State":"running"}]`)
	})
	mux.HandleFunc("/containers/abc123def456/json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"Config":{"Tty":false}}`)
	})
	mux.HandleFunc("/containers/abc123def456/logs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("follow") != "1" || r.URL.Query().Get("timestamps") != "1" {
			http.Error(w, "bad query", 400)
			return
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		w.Write(frame(1, now+` {"level":"error","msg":"payment failed"}`+"\n"))
		w.Write(frame(2, now+" WARN slow query\n"))
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	defer srv.Close()

	pos := LoadPositions("")
	d := NewDocker(dockerapi.New(sock), pos, quiet)
	d.startedAt = time.Now().Add(-time.Hour) // treat the container as new: no 'since'
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := d.discover(ctx); err != nil {
		t.Fatal(err)
	}
	var got []string
	deadline := time.Now().Add(3 * time.Second)
	for len(got) < 2 && time.Now().Before(deadline) {
		for _, e := range d.Drain(10) {
			if e.Service != "web" || e.Source != "docker:shop-web-1" {
				t.Errorf("labels: service=%q source=%q", e.Service, e.Source)
			}
			got = append(got, e.Level+":"+e.Message)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if strings.Join(got, "|") != "error:payment failed|warn:WARN slow query" {
		t.Errorf("entries = %q", got)
	}
	if pos.container("abc123def456") == 0 {
		t.Error("position not recorded")
	}
}
