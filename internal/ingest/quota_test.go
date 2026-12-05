package ingest

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/quota"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Plan limits at ingest: over the sample rate or the host limit, the batch
// is refused with 429 and the Ulm-Drop header (agents drop, not retry); a
// suspended org gets 403. Other orgs are unaffected.
func TestQuotaAtIngest(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p, _ := e.store.SavePlan(ctx, sqlstore.Plan{Name: "Small", SamplesPerSec: 1, MaxHosts: 1}) // bucket of 60 samples
	e.store.SetOrgPlan(ctx, e.orgA, p.ID)
	q := quota.New(e.store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := q.Load(ctx); err != nil {
		t.Fatal(err)
	}
	e.h.WithQuota(q)
	e.reg.AllowNew = q.AllowNewHost
	now := time.Now()

	for i := 0; i < 15; i++ { // 4 samples per batch: 15 batches fill the bucket
		if rec := e.post(t, e.keyA, encode(t, testBatch("m1", now))); rec.Code != http.StatusOK {
			t.Fatalf("batch %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	rec := e.post(t, e.keyA, encode(t, testBatch("m1", now)))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get(quota.DropHeader) != "1" {
		t.Fatalf("over the rate: %d, drop header %q", rec.Code, rec.Header().Get(quota.DropHeader))
	}
	if rec := e.post(t, e.keyB, encode(t, testBatch("m1", now))); rec.Code != http.StatusOK {
		t.Fatalf("org B affected by org A's limit: %d", rec.Code)
	}
	// A second host is over the plan's host limit.
	rec = e.post(t, e.keyA, encode(t, testBatch("m2", now)))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get(quota.DropHeader) != "1" {
		t.Fatalf("second host: %d", rec.Code)
	}
	if n, _ := e.store.CountHosts(ctx, e.orgA); n != 1 {
		t.Errorf("hosts = %d, want 1", n)
	}
	e.store.SuspendOrg(ctx, e.orgB, true, "")
	q.Reload(ctx)
	if rec := e.post(t, e.keyB, encode(t, testBatch("m1", now))); rec.Code != http.StatusForbidden || rec.Header().Get(quota.DropHeader) != "1" {
		t.Fatalf("suspended org: %d", rec.Code)
	}
}
