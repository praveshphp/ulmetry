package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/logstore"
)

func (e *testEnv) seedLogs(t *testing.T, org int64, msgs ...string) {
	t.Helper()
	now := time.Now()
	var recs []logstore.Record
	for i, m := range msgs {
		recs = append(recs, logstore.Record{
			Labels: logstore.Labels{HostID: 1, Host: "web1", Service: "nginx", Source: "/var/log/access.log", Level: "error"},
			Entry:  logstore.Entry{Ts: now.Add(-time.Duration(len(msgs)-i) * time.Second).UnixNano(), Msg: m, Fields: []logstore.Field{{Key: "status", Value: "502"}}},
		})
	}
	if err := e.logs.Append(org, recs); err != nil {
		t.Fatal(err)
	}
}

type entryJSON struct {
	Ts      int64             `json:"ts"`
	TsNs    string            `json:"ts_ns"`
	HostID  int64             `json:"host_id"`
	Host    string            `json:"host"`
	Level   string            `json:"level"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields"`
}

func TestLogsSearchAPI(t *testing.T) {
	e := newTestEnv(t)
	e.seedLogs(t, e.orgA, "upstream timed out", `odd "quoted" \ line`, "upstream ok")
	e.seedLogs(t, e.orgB, "upstream timed out in org B")
	alice := e.login(t, "alice@example.com", "alice-password")

	var res struct {
		Entries []entryJSON `json:"entries"`
		Next    string      `json:"next"`
	}
	if code := e.get(t, "/api/v1/logs/search?q=upstream&limit=10", alice, &res); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(res.Entries) != 2 || res.Entries[0].Message != "upstream ok" || res.Entries[1].Message != "upstream timed out" {
		t.Fatalf("entries = %+v", res.Entries)
	}
	got := res.Entries[0]
	ns, _ := strconv.ParseInt(got.TsNs, 10, 64)
	if got.Fields["status"] != "502" || got.Host != "web1" || ns/1e6 != got.Ts {
		t.Errorf("entry = %+v", got)
	}

	// Escaping survives the hand-written JSON.
	e.get(t, `/api/v1/logs/search?q=quoted`, alice, &res)
	if len(res.Entries) != 1 || res.Entries[0].Message != `odd "quoted" \ line` {
		t.Errorf("escaped entry = %+v", res.Entries)
	}
	// Paging: limit 1 gives a cursor that leads to the next entry.
	e.get(t, "/api/v1/logs/search?limit=1", alice, &res)
	if res.Next == "" {
		t.Fatal("no cursor")
	}
	first := res.Entries[0].Message
	e.get(t, "/api/v1/logs/search?limit=1&cursor="+res.Next, alice, &res)
	if len(res.Entries) != 1 || res.Entries[0].Message == first {
		t.Errorf("page 2 = %+v", res.Entries)
	}
	// Bad input is a 400, not a 500.
	if code := e.get(t, "/api/v1/logs/search?host=abc", alice, nil); code != 400 {
		t.Errorf("bad host: %d", code)
	}
	if code := e.get(t, "/api/v1/logs/search?start=1&end=99999999", alice, nil); code != 400 {
		t.Errorf("huge range: %d", code)
	}
}

func TestLogsHistogramAndLabels(t *testing.T) {
	e := newTestEnv(t)
	e.seedLogs(t, e.orgA, "a", "b", "c")
	alice := e.login(t, "alice@example.com", "alice-password")
	var h struct {
		Counts []int64 `json:"counts"`
	}
	if code := e.get(t, "/api/v1/logs/histogram?buckets=12", alice, &h); code != 200 || len(h.Counts) != 12 {
		t.Fatalf("histogram %d %+v", code, h)
	}
	var total int64
	for _, c := range h.Counts {
		total += c
	}
	if total != 3 {
		t.Errorf("histogram total %d", total)
	}
	var l struct {
		Services []string `json:"services"`
		Levels   []string `json:"levels"`
		Hosts    []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"hosts"`
	}
	e.get(t, "/api/v1/logs/labels", alice, &l)
	if len(l.Services) != 1 || l.Services[0] != "nginx" || len(l.Hosts) != 1 || l.Hosts[0].Name != "web1" {
		t.Errorf("labels = %+v", l)
	}
}

func TestLogsTailSSE(t *testing.T) {
	e := newTestEnv(t)
	alice := e.login(t, "alice@example.com", "alice-password")
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/api/v1/logs/tail?q=boom", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: alice})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("content type %q", resp.Header.Get("Content-Type"))
	}
	r := bufio.NewReader(resp.Body)
	r.ReadString('\n') // ": connected"
	r.ReadString('\n')

	// Wait until the subscription is registered, then publish.
	for i := 0; i < 100 && !e.logs.Hub.HasSubscribers(e.orgA); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	e.seedLogs(t, e.orgB, "boom in org B") // other org: must not arrive
	e.seedLogs(t, e.orgA, "quiet line", "boom here")

	done := make(chan string, 1)
	go func() {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				done <- "ERR " + err.Error()
				return
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				done <- data
				return
			}
		}
	}()
	select {
	case data := <-done:
		var ev entryJSON
		if err := json.Unmarshal([]byte(data), &ev); err != nil || ev.Message != "boom here" {
			t.Errorf("event %q (%v)", data, err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no SSE event")
	}
}
