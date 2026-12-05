package ingest

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/agentconf"
	"github.com/praveshphp/ulmetry/internal/auth"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

func TestRemoteConfigFlow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	conf := agentconf.New(e.store)
	e.h.WithConfig(conf)
	keys := auth.NewKeyCache(e.store, slog.New(slog.DiscardHandler))
	keys.Reload(ctx)
	ch := NewConfigHandler(keys, e.store, conf)

	// 1. A metrics batch: the response names the host and version 0.
	rec := e.post(t, e.keyA, encode(t, testBatch("machine-1", time.Now())))
	var ir pb.IngestResponse
	if err := ir.UnmarshalVT(rec.Body.Bytes()); err != nil || ir.HostId == 0 || ir.ConfigVersion != 0 {
		t.Fatalf("first response = %+v, %v", &ir, err)
	}
	// 2. An org-wide config appears: the next response carries its version.
	if err := conf.Set(ctx, e.orgA, 0, "interval: 30s\n"); err != nil {
		t.Fatal(err)
	}
	rec = e.post(t, e.keyA, encode(t, testBatch("machine-1", time.Now())))
	ir.UnmarshalVT(rec.Body.Bytes())
	if ir.ConfigVersion == 0 {
		t.Fatal("config version not announced")
	}
	// 3. The agent fetches it with its host ID.
	get := func(key string, host int64) (int, agentconf.Config) {
		r := httptest.NewRequest(http.MethodGet, "/ingest/v1/config?host_id="+strconv.FormatInt(host, 10), nil)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		ch.ServeHTTP(w, r)
		var c agentconf.Config
		json.NewDecoder(w.Body).Decode(&c)
		return w.Code, c
	}
	code, c := get(e.keyA, ir.HostId)
	if code != 200 || c.Org != "interval: 30s\n" || c.Version != ir.ConfigVersion {
		t.Errorf("fetch = %d %+v (want version %d)", code, c, ir.ConfigVersion)
	}
	// Org B's key can't read org A's host, nor can a read key.
	if code, _ := get(e.keyB, ir.HostId); code != http.StatusNotFound {
		t.Errorf("other org's key: %d", code)
	}
	if code, _ := get(e.readA, ir.HostId); code != http.StatusUnauthorized {
		t.Errorf("read key: %d", code)
	}
	// 4. The agent reports the applied version; the registry keeps it.
	b := testBatch("machine-1", time.Now())
	b.Host.ConfigVersion = c.Version
	e.post(t, e.keyA, encode(t, b))
	if live, ok := e.reg.Get(e.orgA, ir.HostId); !ok || live.Latest.ConfigVersion != c.Version {
		t.Errorf("applied version not recorded: %+v", live.Latest.ConfigVersion)
	}
}
