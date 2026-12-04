package logstore

import (
	"sync"
	"sync/atomic"
)

// Hub fans freshly ingested entries out to live-tail subscribers.
// Matching happens in the ingest goroutine; each subscriber gets a buffered
// channel, and a slow subscriber loses entries (counted in Dropped) rather
// than slowing ingest down.
type Hub struct {
	mu   sync.RWMutex
	subs map[int64]map[*Subscription]struct{}
}

// Subscription receives live entries for one org and filter.
type Subscription struct {
	C       chan Hit
	Dropped atomic.Int64
	org     int64
	filter  *Filter
}

// NewHub returns an empty hub.
func NewHub() *Hub { return &Hub{subs: map[int64]map[*Subscription]struct{}{}} }

// Subscribe starts a live tail for org with q's filters and text. Call
// Unsubscribe when done.
func (h *Hub) Subscribe(org int64, q Query) *Subscription {
	s := &Subscription{C: make(chan Hit, 1000), org: org, filter: NewFilter(q)}
	h.mu.Lock()
	if h.subs[org] == nil {
		h.subs[org] = map[*Subscription]struct{}{}
	}
	h.subs[org][s] = struct{}{}
	h.mu.Unlock()
	return s
}

// Unsubscribe stops a subscription and closes its channel.
func (h *Hub) Unsubscribe(s *Subscription) {
	h.mu.Lock()
	if set := h.subs[s.org]; set != nil {
		if _, ok := set[s]; ok {
			delete(set, s)
			close(s.C)
		}
		if len(set) == 0 {
			delete(h.subs, s.org)
		}
	}
	h.mu.Unlock()
}

// HasSubscribers reports whether anyone is tailing org's logs.
func (h *Hub) HasSubscribers(org int64) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.subs[org]) > 0
}

// Publish sends matching records to org's subscribers.
func (h *Hub) Publish(org int64, recs []Record) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for s := range h.subs[org] {
		for i := range recs {
			r := &recs[i]
			if !s.filter.Match(r) {
				continue
			}
			// Non-blocking send: drop if the subscriber is behind.
			select {
			case s.C <- Hit{Labels: r.Labels, Entry: r.Entry}:
			default:
				s.Dropped.Add(1)
			}
		}
	}
}
