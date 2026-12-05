package tracestore

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/klauspost/compress/zstd"
)

const (
	maxBlockRaw    = 1 << 20
	segmentMaxSize = 256 << 20
	segmentMaxAge  = time.Hour
	// lateTolerance: summaries of later parts of a trace can start up to
	// this much after its first part; "recent" search scans that far past
	// its last match before stopping.
	lateTolerance = int64(10 * time.Minute)
)

// ErrBackpressure means sealing can't keep up; ingest answers 503.
var ErrBackpressure = errors.New("tracestore: too much unsealed data, retry later")

// Options configure an org store.
type Options struct {
	Retention     time.Duration // default 3 days
	FlushInterval time.Duration // default 5 min
	HeadMaxBytes  int           // default 32 MB
}

func (o *Options) defaults() {
	if o.Retention == 0 {
		o.Retention = 72 * time.Hour
	}
	if o.FlushInterval == 0 {
		o.FlushInterval = 5 * time.Minute
	}
	if o.HeadMaxBytes == 0 {
		o.HeadMaxBytes = 32 << 20
	}
}

type head struct {
	traces  map[TraceID][]Span
	bytes   int
	created time.Time
}

func newHead() *head { return &head{traces: map[TraceID][]Span{}, created: time.Now()} }

// store is one org's trace store. Safe for concurrent use.
type store struct {
	dir  string
	opts Options
	log  *slog.Logger
	db   *pebble.DB

	mu         sync.RWMutex // guards head, flushing
	head       *head
	flushing   *head
	walMu      sync.Mutex // lock order: mu, then walMu
	wal        *os.File
	walW       *bufio.Writer
	walSeq     int
	pendingWAL []int

	flushMu  sync.Mutex // guards seg*
	segID    uint32
	segFile  *os.File
	segSize  int64
	segStart time.Time
	enc      *zstd.Encoder

	readersMu sync.Mutex
	readers   map[uint32]*os.File

	seq        atomic.Uint64
	lastUsed   atomic.Int64
	retainedAt time.Time // last retention pass (only used by the manager's Run goroutine)
}

var crcTable = crc32.MakeTable(crc32.Castagnoli)

var decoder, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(0), zstd.WithDecoderMaxMemory(64<<20))

func openStore(dir string, opts Options, cache *pebble.Cache, log *slog.Logger) (*store, error) {
	opts.defaults()
	for _, d := range []string{"index", "segments", "wal"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o750); err != nil {
			return nil, err
		}
	}
	db, err := pebble.Open(filepath.Join(dir, "index"), &pebble.Options{Cache: cache, MemTableSize: 2 << 20, Logger: pebbleLogger{log}})
	if err != nil {
		return nil, fmt.Errorf("open trace index: %w", err)
	}
	enc, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	s := &store{dir: dir, opts: opts, log: log, db: db, enc: enc, head: newHead(), readers: map[uint32]*os.File{}}
	s.seq.Store(uint64(time.Now().UnixNano()))
	s.lastUsed.Store(time.Now().UnixNano())
	s.segID = maxNumbered(filepath.Join(dir, "segments"), ".seg")
	walSeqs := numbered(filepath.Join(dir, "wal"), ".wal")
	for _, n := range walSeqs { // replay unsealed spans into the head
		replayWAL(filepath.Join(dir, "wal", walName(n)), func(spans []Span) { s.appendToHead(spans) })
	}
	next := 1
	if len(walSeqs) > 0 {
		next = walSeqs[len(walSeqs)-1] + 1
	}
	if err := s.openWAL(next); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func walName(n int) string    { return fmt.Sprintf("%08d.wal", n) }
func segName(n uint32) string { return fmt.Sprintf("%08d.seg", n) }

func numbered(dir, ext string) []int {
	ents, _ := os.ReadDir(dir)
	var out []int
	for _, e := range ents {
		if s, ok := strings.CutSuffix(e.Name(), ext); ok {
			if n, err := strconv.Atoi(s); err == nil {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out
}

func maxNumbered(dir, ext string) uint32 {
	n := numbered(dir, ext)
	if len(n) == 0 {
		return 0
	}
	return uint32(n[len(n)-1])
}

func (s *store) openWAL(n int) error {
	f, err := os.OpenFile(filepath.Join(s.dir, "wal", walName(n)), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	s.wal, s.walW, s.walSeq = f, bufio.NewWriterSize(f, 4<<20), n
	return nil
}

// replayWAL reads records [len u32][crc u32][payload] until a torn tail.
func replayWAL(path string, fn func([]Span)) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return
		}
		n := binary.LittleEndian.Uint32(hdr[:])
		if n > 256<<20 {
			return
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil || crc32.Checksum(buf, crcTable) != binary.LittleEndian.Uint32(hdr[4:]) {
			return
		}
		spans, err := decodeSpans(buf)
		if err != nil {
			return
		}
		fn(spans)
	}
}

// Append stores spans (already sampled) in the head and WAL.
func (s *store) Append(spans []Span) error {
	if len(spans) == 0 {
		return nil
	}
	s.lastUsed.Store(time.Now().UnixNano())
	payload := encodeSpans(nil, spans)
	var hdr [8]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(payload)))
	binary.LittleEndian.PutUint32(hdr[4:], crc32.Checksum(payload, crcTable))
	s.mu.Lock()
	defer s.mu.Unlock()
	inFlight := s.head.bytes
	if s.flushing != nil {
		inFlight += s.flushing.bytes
	}
	if inFlight > 8*s.opts.HeadMaxBytes {
		return ErrBackpressure
	}
	s.walMu.Lock()
	_, err := s.walW.Write(hdr[:])
	if err == nil {
		_, err = s.walW.Write(payload)
	}
	s.walMu.Unlock()
	if err != nil {
		return fmt.Errorf("trace wal: %w", err)
	}
	s.appendToHead(spans)
	return nil
}

func (s *store) appendToHead(spans []Span) {
	for _, sp := range spans {
		s.head.traces[sp.TraceID] = append(s.head.traces[sp.TraceID], sp)
		s.head.bytes += sp.size()
	}
}

func (s *store) syncWAL() error {
	s.walMu.Lock()
	defer s.walMu.Unlock()
	if err := s.walW.Flush(); err != nil {
		return err
	}
	return s.wal.Sync()
}

func (s *store) needsFlush() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.flushing != nil || s.head.bytes >= s.opts.HeadMaxBytes ||
		(s.head.bytes > 0 && time.Since(s.head.created) >= s.opts.FlushInterval)
}

// Index keys.
const (
	prefixTrace   = 't' // t traceID(16) seq(8) → seg(4) off(8) len(4)
	prefixSummary = 's' // s start(8) traceID(16) seq(8) → summary
	prefixSegment = 'g' // g seg(4) → max end time
)

func traceKey(t TraceID, seq uint64) []byte {
	k := make([]byte, 25)
	k[0] = prefixTrace
	copy(k[1:], t[:])
	binary.BigEndian.PutUint64(k[17:], seq)
	return k
}

func summaryKey(start int64, t TraceID, seq uint64) []byte {
	k := make([]byte, 33)
	k[0] = prefixSummary
	binary.BigEndian.PutUint64(k[1:], uint64(max(start, 0)))
	copy(k[9:], t[:])
	binary.BigEndian.PutUint64(k[25:], seq)
	return k
}

func summaryBound(ts int64) []byte {
	k := make([]byte, 9)
	k[0] = prefixSummary
	binary.BigEndian.PutUint64(k[1:], uint64(max(ts, 0)))
	return k
}

// Flush seals the head into blocks and index entries.
func (s *store) Flush() error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.mu.Lock()
	if s.flushing == nil {
		if s.head.bytes == 0 {
			s.mu.Unlock()
			return nil
		}
		s.walMu.Lock()
		err := s.rotateWAL()
		s.walMu.Unlock()
		if err != nil {
			s.mu.Unlock()
			return err
		}
		s.flushing, s.head = s.head, newHead()
	}
	h := s.flushing
	s.mu.Unlock()

	batch := s.db.NewBatch()
	defer batch.Close()
	segMax := map[uint32]int64{}
	// Pack whole traces into blocks of up to ~1 MB.
	ids := make([]TraceID, 0, len(h.traces))
	for t := range h.traces {
		ids = append(ids, t)
	}
	var raw, comp []byte
	var inBlock []TraceID
	var blockSpans []Span
	size := 0
	writeBlock := func() error {
		if len(blockSpans) == 0 {
			return nil
		}
		raw = encodeSpans(raw[:0], blockSpans)
		comp = s.enc.EncodeAll(raw, comp[:0])
		seg, off, err := s.writeSegment(comp)
		if err != nil {
			return err
		}
		ref := make([]byte, 16)
		binary.BigEndian.PutUint32(ref[0:], seg)
		binary.BigEndian.PutUint64(ref[4:], uint64(off))
		binary.BigEndian.PutUint32(ref[12:], uint32(len(comp)))
		for _, t := range inBlock {
			seq := s.seq.Add(1)
			spans := h.traces[t]
			sum := summarize(spans)
			batch.Set(traceKey(t, seq), ref, nil)
			batch.Set(summaryKey(sum.Start, t, seq), encodeSummary(sum), nil)
			segMax[seg] = max(segMax[seg], sum.Start+sum.Duration)
		}
		inBlock, blockSpans, size = inBlock[:0], blockSpans[:0], 0
		return nil
	}
	for _, t := range ids {
		spans := h.traces[t]
		sz := 0
		for i := range spans {
			sz += spans[i].size()
		}
		if size > 0 && size+sz > maxBlockRaw {
			if err := writeBlock(); err != nil {
				return err
			}
		}
		inBlock = append(inBlock, t)
		blockSpans = append(blockSpans, spans...)
		size += sz
	}
	if err := writeBlock(); err != nil {
		return err
	}
	if s.segFile != nil {
		if err := s.segFile.Sync(); err != nil {
			return err
		}
	}
	for seg, maxTs := range segMax {
		k := []byte{prefixSegment, 0, 0, 0, 0}
		binary.BigEndian.PutUint32(k[1:], seg)
		if v, closer, err := s.db.Get(k); err == nil {
			old, _ := binary.Uvarint(v)
			closer.Close()
			maxTs = max(maxTs, int64(old))
		}
		batch.Set(k, binary.AppendUvarint(nil, uint64(maxTs)), nil)
	}
	s.mu.Lock()
	err := batch.Commit(pebble.Sync)
	if err == nil {
		s.flushing = nil
	}
	pending := s.pendingWAL
	if err == nil {
		s.pendingWAL = nil
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	for _, n := range pending {
		os.Remove(filepath.Join(s.dir, "wal", walName(n)))
	}
	return nil
}

// rotateWAL closes the current WAL file and starts the next. Caller holds
// mu and walMu.
func (s *store) rotateWAL() error {
	if err := s.walW.Flush(); err != nil {
		return err
	}
	if err := s.wal.Sync(); err != nil {
		return err
	}
	s.wal.Close()
	s.pendingWAL = append(s.pendingWAL, numbered(filepath.Join(s.dir, "wal"), ".wal")...)
	return s.openWAL(s.walSeq + 1)
}

func (s *store) writeSegment(block []byte) (uint32, int64, error) {
	if s.segFile == nil || s.segSize >= segmentMaxSize || time.Since(s.segStart) >= segmentMaxAge {
		if s.segFile != nil {
			s.segFile.Sync()
			s.segFile.Close()
		}
		s.segID++
		f, err := os.OpenFile(filepath.Join(s.dir, "segments", segName(s.segID)), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o640)
		if err != nil {
			return 0, 0, err
		}
		s.segFile, s.segSize, s.segStart = f, 0, time.Now()
	}
	off := s.segSize
	if _, err := s.segFile.Write(block); err != nil {
		return 0, 0, err
	}
	s.segSize += int64(len(block))
	return s.segID, off, nil
}

func (s *store) readBlock(ref []byte) ([]Span, error) {
	if len(ref) != 16 {
		return nil, errCorrupt
	}
	seg := binary.BigEndian.Uint32(ref[0:])
	off := int64(binary.BigEndian.Uint64(ref[4:]))
	n := int(binary.BigEndian.Uint32(ref[12:]))
	s.readersMu.Lock()
	f, ok := s.readers[seg]
	if !ok {
		var err error
		if f, err = os.Open(filepath.Join(s.dir, "segments", segName(seg))); err != nil {
			s.readersMu.Unlock()
			return nil, err
		}
		s.readers[seg] = f
	}
	s.readersMu.Unlock()
	comp := make([]byte, n)
	if _, err := f.ReadAt(comp, off); err != nil {
		return nil, err
	}
	raw, err := decoder.DecodeAll(comp, nil)
	if err != nil {
		return nil, err
	}
	return decodeSpans(raw)
}

// Get returns every stored span of a trace, sorted by start time.
func (s *store) Get(t TraceID) ([]Span, error) {
	s.lastUsed.Store(time.Now().UnixNano())
	var out []Span
	s.mu.RLock()
	for _, h := range []*head{s.head, s.flushing} {
		if h != nil {
			out = append(out, h.traces[t]...)
		}
	}
	lo := traceKey(t, 0)
	hi := traceKey(t, ^uint64(0))
	it, err := s.db.NewIter(&pebble.IterOptions{LowerBound: lo, UpperBound: hi})
	s.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	defer it.Close()
	seen := map[string]bool{} // a block can hold the trace once per key
	for it.First(); it.Valid(); it.Next() {
		ref := string(it.Value())
		if seen[ref] {
			continue
		}
		seen[ref] = true
		spans, err := s.readBlock(it.Value())
		if err != nil {
			return nil, err
		}
		for _, sp := range spans {
			if sp.TraceID == t {
				out = append(out, sp)
			}
		}
	}
	slices.SortFunc(out, func(a, b Span) int {
		switch {
		case a.Start < b.Start:
			return -1
		case a.Start > b.Start:
			return 1
		}
		return 0
	})
	return out, it.Error()
}

// Query selects traces.
type Query struct {
	Start, End  int64 // Unix ns
	Service     string
	Route       string // matches the root's route or name
	ErrorsOnly  bool
	MinDuration int64 // ns
	Limit       int
	Slowest     bool // sort by duration instead of recency
}

// ErrBadQuery wraps invalid queries.
var ErrBadQuery = errors.New("bad trace query")

const scanBudget = 500_000 // summaries read per search at most

func (q *Query) match(s *Summary) bool {
	return q.matchEndpoint(s) &&
		(!q.ErrorsOnly || s.Error) &&
		s.Duration >= q.MinDuration &&
		s.Start+s.Duration >= q.Start && s.Start <= q.End
}

// matchEndpoint: the service/route filter matches the trace's root, or
// any request span in it (a downstream service and its endpoint).
func (q *Query) matchEndpoint(s *Summary) bool {
	if q.Service == "" && q.Route == "" {
		return true
	}
	if (q.Service == "" || s.Service == q.Service) && (q.Route == "" || s.Route == q.Route || s.Name == q.Route) {
		return true
	}
	for _, e := range s.Endpoints {
		if (q.Service == "" || e.Service == q.Service) && (q.Route == "" || e.Route == q.Route) {
			return true
		}
	}
	return false
}

// Search returns matching trace summaries: newest first, or slowest first.
// partial reports that the scan budget ran out.
func (s *store) Search(q Query) (out []Summary, partial bool, err error) {
	s.lastUsed.Store(time.Now().UnixNano())
	merged := map[TraceID]Summary{}
	add := func(sum Summary) {
		if old, ok := merged[sum.TraceID]; ok {
			sum = merge(old, sum)
		}
		merged[sum.TraceID] = sum
	}
	s.mu.RLock()
	for _, h := range []*head{s.head, s.flushing} {
		if h == nil {
			continue
		}
		for _, spans := range h.traces {
			add(summarize(spans))
		}
	}
	it, err := s.db.NewIter(&pebble.IterOptions{LowerBound: summaryBound(q.Start - lateTolerance), UpperBound: summaryBound(q.End + 1)})
	s.mu.RUnlock()
	if err != nil {
		return nil, false, err
	}
	defer it.Close()

	scanned, matched := 0, 0
	oldestMatch := int64(1<<63 - 1)
	for it.Last(); it.Valid(); it.Prev() { // newest first
		k := it.Key()
		if len(k) != 33 {
			continue
		}
		start := int64(binary.BigEndian.Uint64(k[1:]))
		if !q.Slowest && matched >= q.Limit && start < oldestMatch-lateTolerance {
			break // older parts can't change the newest results any more
		}
		if scanned++; scanned > scanBudget {
			partial = true
			break
		}
		var t TraceID
		copy(t[:], k[9:25])
		sum, err := decodeSummary(t, start, it.Value())
		if err != nil {
			continue
		}
		add(sum)
		if m := merged[t]; q.match(&m) {
			matched++
			oldestMatch = min(oldestMatch, m.Start)
		}
	}
	for _, sum := range merged {
		if q.match(&sum) {
			out = append(out, sum)
		}
	}
	slices.SortFunc(out, func(a, b Summary) int {
		x, y := a.Start, b.Start
		if q.Slowest {
			x, y = a.Duration, b.Duration
		}
		switch {
		case x > y:
			return -1
		case x < y:
			return 1
		}
		return 0
	})
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, partial, it.Error()
}

// EnforceRetention deletes segments whose newest span is past retention.
func (s *store) EnforceRetention(now time.Time) error {
	return s.enforceRetention(now, s.opts.Retention)
}

// enforceRetention is EnforceRetention with an org-specific period.
func (s *store) enforceRetention(now time.Time, retention time.Duration) error {
	cutoff := now.Add(-retention).UnixNano()
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	expired := map[uint32]bool{}
	it, err := s.db.NewIter(&pebble.IterOptions{LowerBound: []byte{prefixSegment}, UpperBound: []byte{prefixSegment + 1}})
	if err != nil {
		return err
	}
	for it.First(); it.Valid(); it.Next() {
		maxTs, _ := binary.Uvarint(it.Value())
		seg := binary.BigEndian.Uint32(it.Key()[1:])
		if int64(maxTs) < cutoff && !(s.segFile != nil && seg == s.segID) {
			expired[seg] = true
		}
	}
	it.Close()
	if len(expired) == 0 {
		return nil
	}
	batch := s.db.NewBatch()
	defer batch.Close()
	// Summaries older than the cutoff go; trace keys pointing into expired
	// segments go.
	batch.DeleteRange([]byte{prefixSummary}, summaryBound(cutoff-lateTolerance), nil)
	tit, err := s.db.NewIter(&pebble.IterOptions{LowerBound: []byte{prefixTrace}, UpperBound: []byte{prefixTrace + 1}})
	if err != nil {
		return err
	}
	for tit.First(); tit.Valid(); tit.Next() {
		if v := tit.Value(); len(v) == 16 && expired[binary.BigEndian.Uint32(v)] {
			batch.Delete(slices.Clone(tit.Key()), nil)
		}
	}
	tit.Close()
	for seg := range expired {
		k := []byte{prefixSegment, 0, 0, 0, 0}
		binary.BigEndian.PutUint32(k[1:], seg)
		batch.Delete(k, nil)
	}
	if err := batch.Commit(pebble.Sync); err != nil {
		return err
	}
	s.readersMu.Lock()
	for seg := range expired {
		if f, ok := s.readers[seg]; ok {
			f.Close()
			delete(s.readers, seg)
		}
		os.Remove(filepath.Join(s.dir, "segments", segName(seg)))
	}
	s.readersMu.Unlock()
	return nil
}

func (s *store) Close() error {
	err := s.Flush()
	s.walMu.Lock()
	s.walW.Flush()
	s.wal.Close()
	s.walMu.Unlock()
	if s.segFile != nil {
		s.segFile.Close()
	}
	s.readersMu.Lock()
	for _, f := range s.readers {
		f.Close()
	}
	s.readersMu.Unlock()
	s.enc.Close()
	return errors.Join(err, s.db.Close())
}

type pebbleLogger struct{ log *slog.Logger }

func (l pebbleLogger) Infof(format string, args ...any) {
	l.log.Debug("pebble: " + fmt.Sprintf(format, args...))
}
func (l pebbleLogger) Errorf(format string, args ...any) {
	l.log.Warn("pebble: " + fmt.Sprintf(format, args...))
}
func (l pebbleLogger) Fatalf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	l.log.Error("pebble fatal: " + msg)
	panic(msg)
}
