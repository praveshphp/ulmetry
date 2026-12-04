package logs

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// Docker follows the logs of running containers through the Docker Engine
// API on its Unix socket. It is a deliberately small client: the official
// SDK would add megabytes to the agent.
//
// Every 10 s it lists running containers and starts one follower goroutine
// per new container. Followers push entries into a buffered channel that
// the collector drains every second; if it is full, entries are dropped
// (counted) rather than blocking the container's log stream.
type Docker struct {
	socket string
	pos    *Positions
	log    *slog.Logger
	client *http.Client

	out     chan *pb.LogEntry
	Dropped atomic.Int64

	mu        sync.Mutex
	active    map[string]bool
	startedAt time.Time
}

// NewDocker creates a Docker log source for the socket at path.
func NewDocker(socket string, pos *Positions, log *slog.Logger) *Docker {
	tr := &http.Transport{
		// Every request goes to the Unix socket, whatever the URL host.
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns: 2,
	}
	return &Docker{
		socket: socket, pos: pos, log: log,
		client:    &http.Client{Transport: tr}, // no timeout: log streams are long-lived
		out:       make(chan *pb.LogEntry, 10000),
		active:    map[string]bool{},
		startedAt: time.Now(),
	}
}

type containerSummary struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Labels map[string]string `json:"Labels"`
	State  string            `json:"State"`
}

// Run discovers containers every 10 s until ctx is cancelled.
func (d *Docker) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		if err := d.discover(ctx); err != nil && ctx.Err() == nil {
			d.log.Debug("docker discovery", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (d *Docker) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("docker %s: %s", path, resp.Status)
	}
	return resp, nil
}

func (d *Docker) discover(ctx context.Context) error {
	listCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := d.get(listCtx, "/containers/json")
	if err != nil {
		return err
	}
	var list []containerSummary
	err = json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&list)
	resp.Body.Close()
	if err != nil {
		return err
	}
	for _, c := range list {
		d.mu.Lock()
		running := d.active[c.ID]
		if !running {
			d.active[c.ID] = true
		}
		d.mu.Unlock()
		if !running {
			go d.follow(ctx, c) // one goroutine per container, ends with its stream
		}
	}
	return nil
}

// follow streams one container's logs until the stream ends (container
// stopped) or ctx is cancelled.
func (d *Docker) follow(ctx context.Context, c containerSummary) {
	defer func() {
		d.mu.Lock()
		delete(d.active, c.ID)
		d.mu.Unlock()
	}()
	name := strings.TrimPrefix(firstOr(c.Names, c.ID[:min(12, len(c.ID))]), "/")
	service := c.Labels["com.docker.compose.service"]
	if service == "" {
		service = name
	}
	source := "docker:" + name

	tty, err := d.isTTY(ctx, c.ID)
	if err != nil {
		d.log.Debug("docker inspect", "container", name, "err", err)
		return
	}
	// Resume after the last line we shipped; for containers already running
	// when the agent started, don't fetch their whole history.
	last := d.pos.container(c.ID)
	since := last
	if since == 0 && time.Since(d.startedAt) < 15*time.Second {
		since = time.Now().UnixNano()
	}
	q := "follow=1&stdout=1&stderr=1&timestamps=1"
	if since > 0 {
		q += "&since=" + strconv.FormatInt(since/1e9, 10) + "." + fmt.Sprintf("%09d", since%1e9)
	}
	resp, err := d.get(ctx, "/containers/"+c.ID+"/logs?"+q)
	if err != nil {
		d.log.Debug("docker logs", "container", name, "err", err)
		return
	}
	defer resp.Body.Close()
	d.log.Info("following container logs", "container", name)

	emit := func(line []byte) {
		ts, rest := splitDockerTimestamp(line)
		if ts <= last && last > 0 {
			return // already shipped before a restart
		}
		e := toEntry(parseLine(ParserAuto, rest), source, service, time.Now())
		if ts > 0 {
			e.TimestampNs = ts
			d.pos.setContainer(c.ID, ts)
		}
		select {
		case d.out <- e:
		default:
			d.Dropped.Add(1)
		}
	}
	if tty {
		readLines(resp.Body, emit)
	} else {
		readMultiplexed(resp.Body, emit)
	}
}

func (d *Docker) isTTY(ctx context.Context, id string) (bool, error) {
	resp, err := d.get(ctx, "/containers/"+id+"/json")
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	var info struct {
		Config struct {
			Tty bool `json:"Tty"`
		} `json:"Config"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&info)
	return info.Config.Tty, err
}

// Drain returns up to max queued entries without blocking.
func (d *Docker) Drain(max int) []*pb.LogEntry {
	var out []*pb.LogEntry
	for len(out) < max {
		select {
		case e := <-d.out:
			out = append(out, e)
		default:
			return out
		}
	}
	return out
}

// readLines splits a raw (TTY) stream into lines.
func readLines(r io.Reader, emit func([]byte)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxLineBytes*2)
	for sc.Scan() {
		emit(trimLine(sc.Bytes()))
	}
}

// readMultiplexed decodes Docker's stdout/stderr framing:
// [stream: 1 byte][0 0 0][payload size: uint32 big-endian][payload], and
// splits the payloads (which may cut lines anywhere) into lines.
func readMultiplexed(r io.Reader, emit func([]byte)) {
	br := bufio.NewReaderSize(r, 64<<10)
	var hdr [8]byte
	partial := map[byte][]byte{} // per stream: bytes after the last newline
	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			return
		}
		stream := hdr[0]
		size := binary.BigEndian.Uint32(hdr[4:])
		payload := make([]byte, size)
		if _, err := io.ReadFull(br, payload); err != nil {
			return
		}
		buf := append(partial[stream], payload...)
		for {
			i := indexByte(buf, '\n')
			if i < 0 {
				break
			}
			emit(trimLine(buf[:i]))
			buf = buf[i+1:]
		}
		if len(buf) > maxLineBytes {
			emit(buf[:maxLineBytes])
			buf = nil
		}
		partial[stream] = append([]byte(nil), buf...)
	}
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

func trimLine(b []byte) []byte {
	if len(b) > maxLineBytes {
		b = b[:maxLineBytes]
	}
	for len(b) > 0 && (b[len(b)-1] == '\r' || b[len(b)-1] == '\n') {
		b = b[:len(b)-1]
	}
	return b
}

// splitDockerTimestamp splits "2026-12-04T10:00:00.123456789Z message".
func splitDockerTimestamp(line []byte) (int64, []byte) {
	sp := indexByte(line, ' ')
	if sp < 20 {
		return 0, line
	}
	t, err := time.Parse(time.RFC3339Nano, string(line[:sp]))
	if err != nil {
		return 0, line
	}
	return t.UnixNano(), line[sp+1:]
}

func firstOr(s []string, def string) string {
	if len(s) > 0 {
		return s[0]
	}
	return def
}
