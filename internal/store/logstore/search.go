package logstore

import (
	"container/heap"
	"errors"
	"runtime"
	"slices"
	"sort"
	"sync"

	"github.com/cockroachdb/pebble/v2"
	"github.com/klauspost/compress/zstd"
)

// Query selects log entries. Empty filter lists mean "any".
type Query struct {
	Start, End int64 // Unix nanoseconds, inclusive; required
	HostIDs    []int64
	Services   []string
	Sources    []string
	Levels     []string
	Text       string // words (whole-token match) and "quoted phrases"
	Limit      int
	Cursor     string // from a previous Result.Next
}

// Result is one page of hits, newest first.
type Result struct {
	Hits          []Hit
	Next          string // cursor for the next (older) page; "" when done
	BlocksScanned int    // blocks decompressed
	BlocksSkipped int    // blocks ruled out by their bloom filter
}

// ErrBadQuery wraps invalid queries.
var ErrBadQuery = errors.New("bad log query")

// decoder is shared: DecodeAll is safe for concurrent use.
var decoder, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(0), zstd.WithDecoderMaxMemory(64<<20))

// streamFilter decides which streams a query can match.
type streamFilter struct {
	hosts                     map[int64]bool
	services, sources, levels map[string]bool
}

func newStreamFilter(q *Query) streamFilter {
	set := func(vals []string) map[string]bool {
		if len(vals) == 0 {
			return nil
		}
		m := make(map[string]bool, len(vals))
		for _, v := range vals {
			m[v] = true
		}
		return m
	}
	f := streamFilter{services: set(q.Services), sources: set(q.Sources), levels: set(q.Levels)}
	if len(q.HostIDs) > 0 {
		f.hosts = make(map[int64]bool, len(q.HostIDs))
		for _, h := range q.HostIDs {
			f.hosts[h] = true
		}
	}
	return f
}

func (f *streamFilter) match(l Labels) bool {
	return (f.hosts == nil || f.hosts[l.HostID]) &&
		(f.services == nil || f.services[l.Service]) &&
		(f.sources == nil || f.sources[l.Source]) &&
		(f.levels == nil || f.levels[l.Level])
}

// candidate is one unit of work: a sealed block or an in-memory chunk.
type candidate struct {
	stream       uint64
	labels       Labels
	minTs, maxTs int64
	meta         *blockMeta // nil for head chunks
	entries      []Entry    // head chunks only (a snapshot)
}

// snapshot collects every candidate for a query's streams and time range.
// It holds the read lock only long enough to copy slice headers and open a
// consistent Pebble iterator, so ingest is never blocked by a long search.
func (s *store) snapshot(q *Query, f *streamFilter) ([]candidate, error) {
	s.lastUsed.Store(timeNow().UnixNano())
	s.mu.RLock()
	matching := map[uint64]Labels{}
	for id, l := range s.streams {
		if f.match(l) {
			matching[id] = l
		}
	}
	var cands []candidate
	for _, h := range []*head{s.head, s.flushing} {
		if h == nil {
			continue
		}
		for k, c := range h.chunks {
			l, ok := matching[k.stream]
			if !ok || c.maxTs < q.Start || c.minTs > q.End {
				continue
			}
			cands = append(cands, candidate{stream: k.stream, labels: l, minTs: c.minTs, maxTs: c.maxTs, entries: c.entries})
		}
	}
	// Blocks never span an hour bucket, so any block overlapping [Start,
	// End] has minTs ≥ Start - 1h.
	it, err := s.db.NewIter(&pebble.IterOptions{LowerBound: timeKey(q.Start - hourNs), UpperBound: timeKey(q.End + 1)})
	s.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	defer it.Close()
	if len(matching) == 0 {
		return nil, nil
	}
	for it.First(); it.Valid(); it.Next() {
		m, err := parseBlockMeta(it.Key(), it.Value())
		if err != nil {
			continue
		}
		l, ok := matching[m.stream]
		if !ok || m.maxTs < q.Start {
			continue
		}
		mm := m
		cands = append(cands, candidate{stream: m.stream, labels: l, minTs: m.minTs, maxTs: m.maxTs, meta: &mm})
	}
	return cands, it.Error()
}

// hitHeap is a min-heap by order key: the oldest kept hit is on top, so it
// is the one replaced when a newer match turns up.
type hitHeap []Hit

func (h hitHeap) Len() int           { return len(h) }
func (h hitHeap) Less(i, j int) bool { return h[i].key.less(h[j].key) }
func (h hitHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *hitHeap) Push(x any)        { *h = append(*h, x.(Hit)) }
func (h *hitHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// worker holds per-goroutine scratch space for scanning candidates.
type worker struct {
	m      *matcher
	comp   []byte
	raw    []byte
	bloomB []byte
}

// scan returns up to limit matches from one candidate, newest first, plus
// whether it was skipped by the bloom filter.
func (s *store) scan(w *worker, c *candidate, q *Query, tq *textQuery, tokenHashes []uint64, after *orderKey, limit int) ([]Hit, bool, error) {
	var hits []Hit
	consider := func(ts int64, msg []byte, fieldVals func(func([]byte)), keep func() Entry) {
		if ts < q.Start || ts > q.End {
			return
		}
		k := makeOrderKey(ts, c.stream, msg)
		if after != nil && !k.less(*after) {
			return // at or before the cursor: already returned
		}
		if !w.m.match(msg, fieldVals) {
			return
		}
		hits = append(hits, Hit{Labels: c.labels, Entry: keep(), key: k})
	}

	if c.meta == nil { // in-memory head chunk
		for i := range c.entries {
			e := &c.entries[i]
			fv := func(fn func([]byte)) {
				for _, f := range e.Fields {
					fn(bytesOf(f.Value))
				}
			}
			consider(e.Ts, bytesOf(e.Msg), fv, func() Entry { return *e })
		}
	} else {
		m := c.meta
		if len(tokenHashes) > 0 {
			var err error
			w.bloomB, err = s.readAt(m.seg, m.off+int64(m.clen), m.blen, w.bloomB)
			if err != nil {
				return nil, false, err
			}
			bv, err := parseBloom(w.bloomB)
			if err == nil && !bv.mayContainAll(tokenHashes) {
				return nil, true, nil
			}
		}
		var err error
		if w.comp, err = s.readAt(m.seg, m.off, m.clen, w.comp); err != nil {
			return nil, false, err
		}
		if w.raw, err = decoder.DecodeAll(w.comp, w.raw[:0]); err != nil {
			return nil, false, err
		}
		err = decodeBlock(w.raw, m.minTs, func(v *entryView) bool {
			consider(v.ts, v.msg, v.forEachFieldValue, v.toEntry)
			return true
		})
		if err != nil {
			return nil, false, err
		}
	}
	// Keep only the newest `limit` hits of this candidate.
	if len(hits) > limit {
		slices.SortFunc(hits, func(a, b Hit) int {
			if b.key.less(a.key) {
				return -1
			}
			return 1
		})
		hits = hits[:limit]
	}
	return hits, false, nil
}

// Search returns the newest entries matching q.
func (s *store) Search(q Query) (Result, error) {
	var res Result
	if q.End < q.Start {
		return res, ErrBadQuery
	}
	var after *orderKey
	if q.Cursor != "" {
		k, ok := decodeCursor(q.Cursor)
		if !ok {
			return res, ErrBadQuery
		}
		after = &k
		q.End = min(q.End, k.ts) // nothing newer than the cursor can follow it
	}
	f := newStreamFilter(&q)
	tq := parseText(q.Text)
	hashes := make([]uint64, len(tq.bloomTokens))
	for i, t := range tq.bloomTokens {
		hashes[i] = hashToken(t)
	}
	cands, err := s.snapshot(&q, &f)
	if err != nil {
		return res, err
	}
	// Newest candidates first, so we can stop as soon as the remaining
	// ones are all older than the limit-th best hit found so far.
	sort.Slice(cands, func(i, j int) bool { return cands[i].maxTs > cands[j].maxTs })

	top := &hitHeap{}
	workers := runtime.GOMAXPROCS(0)
	ws := make([]*worker, workers)
	for i := range ws {
		ws[i] = &worker{m: newMatcher(&tq)}
	}
	for i := 0; i < len(cands); {
		if top.Len() >= q.Limit && cands[i].maxTs < (*top)[0].key.ts {
			break // every remaining candidate is older than what we have
		}
		// Scan the next batch of candidates in parallel, one per worker.
		end := min(i+workers, len(cands))
		type out struct {
			hits    []Hit
			skipped bool
			err     error
		}
		outs := make([]out, end-i)
		var wg sync.WaitGroup
		for j := i; j < end; j++ {
			wg.Add(1)
			go func(j int) {
				defer wg.Done()
				h, sk, err := s.scan(ws[j-i], &cands[j], &q, &tq, hashes, after, q.Limit)
				outs[j-i] = out{h, sk, err}
			}(j)
		}
		wg.Wait()
		for j, o := range outs {
			if o.err != nil {
				return res, o.err
			}
			if o.skipped {
				res.BlocksSkipped++
			} else if cands[i+j].meta != nil {
				res.BlocksScanned++
			}
			for _, h := range o.hits {
				if top.Len() < q.Limit {
					heap.Push(top, h)
				} else if (*top)[0].key.less(h.key) {
					(*top)[0] = h
					heap.Fix(top, 0)
				}
			}
		}
		i = end
	}

	res.Hits = make([]Hit, top.Len())
	for i := len(res.Hits) - 1; i >= 0; i-- {
		res.Hits[i] = heap.Pop(top).(Hit) // pops oldest first → fill from the back
	}
	if len(res.Hits) == q.Limit && q.Limit > 0 {
		res.Next = encodeCursor(res.Hits[len(res.Hits)-1].key)
	}
	return res, nil
}

// HistogramResult counts matches per time bucket.
type HistogramResult struct {
	Start, Step int64 // nanoseconds
	Counts      []int64
	Partial     bool // the scan budget ran out; counts are a lower bound
}

// maxHistogramBlocks bounds the work of one histogram with a text filter.
const maxHistogramBlocks = 20000

// Histogram counts matching entries in `buckets` equal time buckets.
// Without a text filter, sealed blocks are not decompressed: their count is
// spread evenly over the time they cover, which is close enough for a chart
// (blocks span at most a few minutes).
func (s *store) Histogram(q Query, buckets int) (HistogramResult, error) {
	res := HistogramResult{Start: q.Start}
	if q.End <= q.Start || buckets <= 0 {
		return res, ErrBadQuery
	}
	res.Step = max(1, (q.End-q.Start+int64(buckets)-1)/int64(buckets))
	res.Counts = make([]int64, buckets)
	bucketOf := func(ts int64) int { return min(buckets-1, int((ts-q.Start)/res.Step)) }

	f := newStreamFilter(&q)
	tq := parseText(q.Text)
	hashes := make([]uint64, len(tq.bloomTokens))
	for i, t := range tq.bloomTokens {
		hashes[i] = hashToken(t)
	}
	cands, err := s.snapshot(&q, &f)
	if err != nil {
		return res, err
	}
	m := newMatcher(&tq)
	w := &worker{m: m}
	scanned := 0
	for i := range cands {
		c := &cands[i]
		if c.meta == nil {
			for j := range c.entries {
				e := &c.entries[j]
				if e.Ts < q.Start || e.Ts > q.End {
					continue
				}
				fv := func(fn func([]byte)) {
					for _, f := range e.Fields {
						fn(bytesOf(f.Value))
					}
				}
				if m.match(bytesOf(e.Msg), fv) {
					res.Counts[bucketOf(e.Ts)]++
				}
			}
			continue
		}
		if tq.empty() {
			spread(res.Counts, c.meta, q.Start, q.End, res.Step)
			continue
		}
		if scanned >= maxHistogramBlocks {
			res.Partial = true
			continue
		}
		scanned++
		hits, _, err := s.scan(w, c, &q, &tq, hashes, nil, int(^uint(0)>>1))
		if err != nil {
			return res, err
		}
		for _, h := range hits {
			res.Counts[bucketOf(h.Entry.Ts)]++
		}
	}
	return res, nil
}

// spread distributes a block's entry count over the buckets it overlaps.
func spread(counts []int64, m *blockMeta, start, end, step int64) {
	lo, hi := max(m.minTs, start), min(m.maxTs, end)
	if hi < lo {
		return
	}
	span := m.maxTs - m.minTs + 1
	overlap := hi - lo + 1
	n := int64(m.count) * overlap / span
	first, last := int((lo-start)/step), int((hi-start)/step)
	last = min(last, len(counts)-1)
	per := n / int64(last-first+1)
	rem := n % int64(last-first+1)
	for b := first; b <= last; b++ {
		counts[b] += per
		if int64(b-first) < rem {
			counts[b]++
		}
	}
}

// LabelValues returns the distinct values of each label among the org's
// streams, for filter dropdowns.
func (s *store) LabelValues() (services, sources, levels []string, hosts map[int64]string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sv, so, lv := map[string]bool{}, map[string]bool{}, map[string]bool{}
	hosts = map[int64]string{}
	for _, l := range s.streams {
		sv[l.Service], so[l.Source], lv[l.Level] = true, true, true
		hosts[l.HostID] = l.Host
	}
	keys := func(m map[string]bool) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			if k != "" {
				out = append(out, k)
			}
		}
		slices.Sort(out)
		return out
	}
	return keys(sv), keys(so), keys(lv), hosts
}
