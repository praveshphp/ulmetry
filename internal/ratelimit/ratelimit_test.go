package ratelimit

import (
	"testing"
	"time"
)

func TestBucket(t *testing.T) {
	now := time.Unix(1000, 0)
	l := New(3, time.Minute)
	l.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if !l.Allow("ip") {
			t.Fatalf("attempt %d refused", i+1)
		}
	}
	if l.Allow("ip") {
		t.Fatal("4th attempt allowed")
	}
	if !l.Allow("other") {
		t.Fatal("keys share a bucket")
	}
	now = now.Add(time.Minute)
	if !l.Allow("ip") || l.Allow("ip") {
		t.Fatal("refill should give exactly one token per minute")
	}
	l.Reset("ip")
	if !l.Allow("ip") {
		t.Fatal("reset didn't refill")
	}
	now = now.Add(time.Hour)
	l.Allow("x") // triggers a sweep
	if len(l.buckets) != 1 {
		t.Errorf("old buckets kept: %d", len(l.buckets))
	}
}
