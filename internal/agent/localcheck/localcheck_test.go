package localcheck

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestProbes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("pong")) }))
	defer srv.Close()
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	closedAddr := closed.Addr().String()
	closed.Close()

	checks := []Check{
		{Name: "web", Type: "http", Target: srv.URL, Keyword: "pong"},
		{Name: "web-kw", Type: "http", Target: srv.URL, Keyword: "missing"},
		{Name: "db", Type: "tcp", Target: srv.Listener.Addr().String()},
		{Name: "down", Type: "tcp", Target: closedAddr},
	}
	for i := range checks {
		if err := checks[i].Validate(); err != nil {
			t.Fatal(err)
		}
	}
	r := NewRunner(checks)
	ctx := context.Background()
	want := map[string]bool{"web": true, "web-kw": false, "db": true, "down": false}
	for _, c := range checks {
		res := r.probe(ctx, c)
		if res.Ok != want[c.Name] {
			t.Errorf("%s: ok=%v err=%q", c.Name, res.Ok, res.Error)
		}
		r.record(res)
	}
	results, samples := r.Take()
	if len(results) != 4 || len(samples) != 8 {
		t.Errorf("results %d samples %d", len(results), len(samples))
	}
	if again, _ := r.Take(); len(again) != 0 {
		t.Error("results returned twice")
	}
}

func TestValidate(t *testing.T) {
	bad := []Check{
		{Name: "", Type: "tcp", Target: "x:1"},
		{Name: "a", Type: "tcp", Target: "no-port"},
		{Name: "a", Type: "http", Target: "example.com"},
		{Name: "a", Type: "udp", Target: "x:1"},
		{Name: "a", Type: "tcp", Target: "x:1", Interval: time.Second},
	}
	for i, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	c := Check{Name: "a", Type: "tcp", Target: "x:1"}
	c.Validate()
	if c.Interval != 30*time.Second || c.Timeout != 5*time.Second {
		t.Errorf("defaults: %+v", c)
	}
}
