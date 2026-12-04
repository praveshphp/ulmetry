package logstore

import "sync"

// Filter matches single records against a query's label filters and text,
// the same way search does. The live-tail hub and log alert counters use
// it. It keeps scratch buffers, guarded by a mutex, so one Filter can be
// shared by goroutines.
type Filter struct {
	streams streamFilter
	text    textQuery
	mu      sync.Mutex
	m       *matcher
}

// NewFilter builds a Filter from q's HostIDs, Services, Sources, Levels and
// Text (time range, limit and cursor are ignored).
func NewFilter(q Query) *Filter {
	f := &Filter{streams: newStreamFilter(&q), text: parseText(q.Text)}
	f.m = newMatcher(&f.text)
	return f
}

// Match reports whether r passes the filter.
func (f *Filter) Match(r *Record) bool {
	if !f.streams.match(r.Labels) {
		return false
	}
	if f.text.empty() {
		return true
	}
	fv := func(fn func([]byte)) {
		for _, fl := range r.Entry.Fields {
			fn(bytesOf(fl.Value))
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.m.match(bytesOf(r.Entry.Msg), fv)
}
