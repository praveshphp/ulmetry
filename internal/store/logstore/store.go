package logstore

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/cockroachdb/pebble/v2"
	"github.com/klauspost/compress/zstd"
)

// Tunables. Exposed through Options where tests need to change them.
const (
	maxBlockRaw    = 1 << 20   // ≤1 MB of encoded entries per block
	segmentMaxSize = 256 << 20 // start a new segment file after 256 MB...
	segmentMaxAge  = time.Hour // ...or after an hour
	hourNs         = int64(time.Hour)
)

// ErrBackpressure is returned when the head is far over its limit because
// sealing can't keep up; ingest answers 503 and the agent retries later.
var ErrBackpressure = errors.New("logstore: too much unsealed data, retry later")

// Options configure an org store.
type Options struct {
	Retention     time.Duration // default 7 days
	FlushInterval time.Duration // seal the head at least this often (default 5 min)
	HeadMaxBytes  int           // seal when the head is this big (default 32 MB)
}

func (o *Options) defaults() {
	if o.Retention == 0 {
		o.Retention = 7 * 24 * time.Hour
	}
	if o.FlushInterval == 0 {
		o.FlushInterval = 5 * time.Minute
	}
	if o.HeadMaxBytes == 0 {
		o.HeadMaxBytes = 32 << 20
	}
}

// head is the unsealed, in-memory part of a store.
type head struct {
	chunks  map[headKey]*chunk
	bytes   int
	created time.Time
}

// headKey splits each stream's head data per hour, so no block ever spans
// an hour boundary (see the time-range scan in search.go).
type headKey struct {
	stream uint64
	hour   int64
}

type chunk struct {
	entries      []Entry
	bytes        int
	minTs, maxTs int64
}

func newHead() *head { return &head{chunks: make(map[headKey]*chunk), created: time.Now()} }

// store is one org's log store. All methods are safe for concurrent use.
type store struct {
	dir  string
	opts Options
	log  *slog.Logger
	db   *pebble.DB

	// mu guards head, flushing, streams and persisted. Searches hold the
	// read lock only while taking a snapshot.
	mu        sync.RWMutex
	head      *head
	flushing  *head // being sealed; still searchable
	streams   map[uint64]Labels
	persisted map[uint64]bool // stream labels already in Pebble

	walMu      sync.Mutex // guards wal; lock order: mu, then walMu
	wal        *wal
	pendingWAL []int // WAL files covered by `flushing`

	flushMu  sync.Mutex // one seal at a time; guards seg*
	segID    uint32
	segFile  *os.File
	segSize  int64
	segStart time.Time
	enc      *zstd.Encoder

	readersMu sync.Mutex
	readers   map[uint32]*os.File

	blockSeq   atomic.Uint64
	lastUsed   atomic.Int64 // Unix nanos, for idle closing
	retainedAt time.Time    // last retention pass (only used by the manager's Run goroutine)
}

func bytesOf(s string) []byte {
	// Zero-copy view of a string's bytes, for read-only use (matching,
	// hashing). Go strings are immutable, so nobody may write to it.
	return unsafe.Slice(unsafe.StringData(s), len(s))
}

// Index keys (one Pebble DB per org, so keys carry no org prefix):
//
//	'b' minTs(8) stream(8) seq(8) → block meta
//	's' stream(8)                 → stream labels
//	'g' segment(4)                → max entry time in that segment
const (
	prefixBlock   = 'b'
	prefixStream  = 's'
	prefixSegment = 'g'
)

func blockKey(minTs int64, stream, seq uint64) []byte {
	k := make([]byte, 25)
	k[0] = prefixBlock
	binary.BigEndian.PutUint64(k[1:], uint64(minTs))
	binary.BigEndian.PutUint64(k[9:], stream)
	binary.BigEndian.PutUint64(k[17:], seq)
	return k
}

func timeKey(ts int64) []byte {
	k := make([]byte, 9)
	k[0] = prefixBlock
	binary.BigEndian.PutUint64(k[1:], uint64(max(ts, 0)))
	return k
}

// blockMeta locates one sealed block.
type blockMeta struct {
	minTs, maxTs int64
	stream       uint64
	seq          uint64
	count        int
	seg          uint32
	off          int64
	clen, blen   int // compressed block length, bloom length
}

func (m *blockMeta) value() []byte {
	b := make([]byte, 0, 40)
	b = binary.AppendUvarint(b, uint64(m.maxTs-m.minTs))
	b = binary.AppendUvarint(b, uint64(m.count))
	b = binary.AppendUvarint(b, uint64(m.seg))
	b = binary.AppendUvarint(b, uint64(m.off))
	b = binary.AppendUvarint(b, uint64(m.clen))
	b = binary.AppendUvarint(b, uint64(m.blen))
	return b
}

func parseBlockMeta(key, val []byte) (blockMeta, error) {
	var m blockMeta
	if len(key) != 25 || key[0] != prefixBlock {
		return m, errBadBlock
	}
	m.minTs = int64(binary.BigEndian.Uint64(key[1:]))
	m.stream = binary.BigEndian.Uint64(key[9:])
	m.seq = binary.BigEndian.Uint64(key[17:])
	var v [6]uint64
	for i := range v {
		n, w := binary.Uvarint(val)
		if w <= 0 {
			return m, errBadBlock
		}
		v[i], val = n, val[w:]
	}
	m.maxTs = m.minTs + int64(v[0])
	m.count, m.seg, m.off, m.clen, m.blen = int(v[1]), uint32(v[2]), int64(v[3]), int(v[4]), int(v[5])
	return m, nil
}

func encodeLabels(l Labels) []byte {
	b := binary.AppendVarint(nil, l.HostID)
	for _, s := range [...]string{l.Host, l.Service, l.Source, l.Level} {
		b = appendString(b, s)
	}
	return b
}

func decodeLabels(b []byte) (Labels, error) {
	var l Labels
	var w int
	if l.HostID, w = binary.Varint(b); w <= 0 {
		return l, errBadBlock
	}
	b = b[w:]
	for _, p := range []*string{&l.Host, &l.Service, &l.Source, &l.Level} {
		v, rest, err := readBytes(b)
		if err != nil {
			return l, err
		}
		*p, b = string(v), rest
	}
	return l, nil
}

// openStore opens (or creates) the store in dir and replays its WAL.
func openStore(dir string, opts Options, cache *pebble.Cache, log *slog.Logger) (*store, error) {
	opts.defaults()
	for _, d := range []string{"index", "segments", "wal"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o750); err != nil {
			return nil, err
		}
	}
	db, err := pebble.Open(filepath.Join(dir, "index"), &pebble.Options{
		Cache:        cache,   // shared across orgs
		MemTableSize: 2 << 20, // the index is small; keep per-org memory low
		Logger:       pebbleLogger{log},
	})
	if err != nil {
		return nil, fmt.Errorf("open log index: %w", err)
	}
	enc, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	s := &store{
		dir: dir, opts: opts, log: log, db: db, enc: enc,
		head: newHead(), streams: map[uint64]Labels{}, persisted: map[uint64]bool{},
		readers: map[uint32]*os.File{},
	}
	s.blockSeq.Store(uint64(time.Now().UnixNano()))
	s.lastUsed.Store(time.Now().UnixNano())

	if err := s.loadStreams(); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.findLastSegment(); err != nil {
		db.Close()
		return nil, err
	}
	// Replay unsealed records into the head; the WAL files stay until the
	// next seal covers them.
	if err := replayWAL(filepath.Join(dir, "wal"), func(recs []Record) { s.appendToHead(recs) }); err != nil {
		db.Close()
		return nil, fmt.Errorf("replay log wal: %w", err)
	}
	if s.wal, err = openWAL(filepath.Join(dir, "wal")); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *store) loadStreams() error {
	it, err := s.db.NewIter(&pebble.IterOptions{LowerBound: []byte{prefixStream}, UpperBound: []byte{prefixStream + 1}})
	if err != nil {
		return err
	}
	defer it.Close()
	for it.First(); it.Valid(); it.Next() {
		l, err := decodeLabels(it.Value())
		if err != nil || len(it.Key()) != 9 {
			continue
		}
		id := binary.BigEndian.Uint64(it.Key()[1:])
		s.streams[id] = l
		s.persisted[id] = true
	}
	return it.Error()
}

func segName(id uint32) string { return fmt.Sprintf("%08d.seg", id) }

func (s *store) findLastSegment() error {
	ents, err := os.ReadDir(filepath.Join(s.dir, "segments"))
	if err != nil {
		return err
	}
	for _, e := range ents {
		if n, ok := strings.CutSuffix(e.Name(), ".seg"); ok {
			if id, err := strconv.ParseUint(n, 10, 32); err == nil && uint32(id) > s.segID {
				s.segID = uint32(id)
			}
		}
	}
	return nil // a new segment is started at the first seal
}

// Append adds records to the head and the WAL. Records must already carry
// server-set host labels.
func (s *store) Append(recs []Record) error {
	if len(recs) == 0 {
		return nil
	}
	s.lastUsed.Store(time.Now().UnixNano())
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
	err := s.wal.append(recs)
	s.walMu.Unlock()
	if err != nil {
		return fmt.Errorf("log wal: %w", err)
	}
	s.appendToHead(recs)
	return nil
}

// appendToHead adds records to the head. Caller holds mu (or is the only
// user, during open).
func (s *store) appendToHead(recs []Record) {
	h := s.head
	for i := range recs {
		r := &recs[i]
		id := r.Labels.ID()
		if _, ok := s.streams[id]; !ok {
			s.streams[id] = r.Labels
		}
		k := headKey{stream: id, hour: r.Entry.Ts / hourNs}
		c := h.chunks[k]
		if c == nil {
			c = &chunk{minTs: r.Entry.Ts, maxTs: r.Entry.Ts}
			h.chunks[k] = c
		}
		c.entries = append(c.entries, r.Entry)
		sz := r.Entry.size()
		c.bytes += sz
		h.bytes += sz
		c.minTs = min(c.minTs, r.Entry.Ts)
		c.maxTs = max(c.maxTs, r.Entry.Ts)
	}
}

// syncWAL fsyncs the WAL; the manager calls it every second.
func (s *store) syncWAL() error {
	s.walMu.Lock()
	defer s.walMu.Unlock()
	return s.wal.sync()
}

// needsFlush reports whether the head should be sealed now.
func (s *store) needsFlush() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.flushing != nil {
		return true // a previous seal failed; retry
	}
	return s.head.bytes >= s.opts.HeadMaxBytes ||
		(s.head.bytes > 0 && time.Since(s.head.created) >= s.opts.FlushInterval)
}

// Flush seals the head into segment blocks and indexes them.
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
		old, err := s.wal.rotate()
		s.walMu.Unlock()
		if err != nil {
			s.mu.Unlock()
			return fmt.Errorf("rotate log wal: %w", err)
		}
		s.flushing, s.head, s.pendingWAL = s.head, newHead(), old
	}
	h := s.flushing
	newStreams := map[uint64]Labels{}
	for k := range h.chunks {
		if !s.persisted[k.stream] {
			newStreams[k.stream] = s.streams[k.stream]
		}
	}
	s.mu.Unlock()

	// Seal outside the lock: ingest and search continue meanwhile.
	batch := s.db.NewBatch()
	defer batch.Close()
	segMax, err := s.seal(h, batch)
	if err != nil {
		return err
	}
	for id, l := range newStreams {
		k := make([]byte, 9)
		k[0] = prefixStream
		binary.BigEndian.PutUint64(k[1:], id)
		batch.Set(k, encodeLabels(l), nil)
	}
	for seg, maxTs := range segMax {
		if err := s.bumpSegmentMax(batch, seg, maxTs); err != nil {
			return err
		}
	}

	// Commit and drop the flushing head atomically with respect to readers,
	// so a search never sees an entry twice (in the index and the head).
	s.mu.Lock()
	err = batch.Commit(pebble.Sync)
	if err == nil {
		s.flushing = nil
		for id := range newStreams {
			s.persisted[id] = true
		}
	}
	pending := s.pendingWAL
	if err == nil {
		s.pendingWAL = nil
	}
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("commit log index: %w", err)
	}
	s.walMu.Lock()
	s.wal.remove(pending)
	s.walMu.Unlock()
	return nil
}

func (s *store) bumpSegmentMax(batch *pebble.Batch, seg uint32, maxTs int64) error {
	k := []byte{prefixSegment, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(k[1:], seg)
	if v, closer, err := s.db.Get(k); err == nil {
		old, _ := binary.Uvarint(v)
		closer.Close()
		maxTs = max(maxTs, int64(old))
	} else if !errors.Is(err, pebble.ErrNotFound) {
		return err
	}
	batch.Set(k, binary.AppendUvarint(nil, uint64(maxTs)), nil)
	return nil
}

// seal writes every chunk of h as blocks to the current segment and adds
// their index keys to batch. It returns each touched segment's max time.
func (s *store) seal(h *head, batch *pebble.Batch) (map[uint32]int64, error) {
	segMax := map[uint32]int64{}
	var raw, comp []byte
	tokenSet := map[uint64]struct{}{}
	var scratch []byte
	for k, c := range h.chunks {
		// Sort a copy: searches may be reading c.entries concurrently.
		entries := slices.Clone(c.entries)
		slices.SortStableFunc(entries, func(a, b Entry) int {
			switch {
			case a.Ts < b.Ts:
				return -1
			case a.Ts > b.Ts:
				return 1
			}
			return 0
		})
		for start := 0; start < len(entries); {
			// Take entries until the block would pass maxBlockRaw.
			end, size := start, 0
			for end < len(entries) && (end == start || size+entries[end].size() <= maxBlockRaw) {
				size += entries[end].size()
				end++
			}
			piece := entries[start:end]
			start = end

			minTs, maxTs := piece[0].Ts, piece[len(piece)-1].Ts
			raw = encodeBlock(raw[:0], minTs, piece)
			comp = s.enc.EncodeAll(raw, comp[:0])

			clear(tokenSet)
			add := func(tok []byte) { tokenSet[hashToken(tok)] = struct{}{} }
			for i := range piece {
				scratch = forEachToken(bytesOf(piece[i].Msg), scratch, add)
				for _, f := range piece[i].Fields {
					scratch = forEachToken(bytesOf(f.Value), scratch, add)
				}
			}
			bb := newBloomBuilder(len(tokenSet))
			for h := range tokenSet {
				bb.addHash(h)
			}
			bloom := bb.marshal()

			seg, off, err := s.writeSegment(comp, bloom)
			if err != nil {
				return nil, err
			}
			m := blockMeta{
				minTs: minTs, maxTs: maxTs, stream: k.stream, seq: s.blockSeq.Add(1),
				count: len(piece), seg: seg, off: off, clen: len(comp), blen: len(bloom),
			}
			batch.Set(blockKey(m.minTs, m.stream, m.seq), m.value(), nil)
			segMax[seg] = max(segMax[seg], maxTs)
		}
	}
	if s.segFile != nil {
		if err := s.segFile.Sync(); err != nil {
			return nil, err
		}
	}
	return segMax, nil
}

// writeSegment appends block + bloom to the current segment, starting a new
// segment file when the current one is too big or too old.
func (s *store) writeSegment(block, bloom []byte) (uint32, int64, error) {
	if s.segFile == nil || s.segSize >= segmentMaxSize || time.Since(s.segStart) >= segmentMaxAge {
		if s.segFile != nil {
			if err := s.segFile.Sync(); err != nil {
				return 0, 0, err
			}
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
	if _, err := s.segFile.Write(bloom); err != nil {
		return 0, 0, err
	}
	s.segSize += int64(len(block) + len(bloom))
	return s.segID, off, nil
}

// readAt reads n bytes at off from a segment, through a cached read handle.
func (s *store) readAt(seg uint32, off int64, n int, buf []byte) ([]byte, error) {
	s.readersMu.Lock()
	f, ok := s.readers[seg]
	if !ok {
		var err error
		f, err = os.Open(filepath.Join(s.dir, "segments", segName(seg)))
		if err != nil {
			s.readersMu.Unlock()
			return nil, err
		}
		s.readers[seg] = f
	}
	s.readersMu.Unlock()
	buf = slices.Grow(buf[:0], n)[:n]
	_, err := f.ReadAt(buf, off) // ReadAt is safe for concurrent use
	return buf, err
}

// EnforceRetention deletes segments whose newest entry is older than the
// retention period, and their index keys.
func (s *store) EnforceRetention(now time.Time) error {
	return s.enforceRetention(now, s.opts.Retention)
}

// enforceRetention is EnforceRetention with an org-specific period.
func (s *store) enforceRetention(now time.Time, retention time.Duration) error {
	cutoff := now.Add(-retention).UnixNano()
	s.flushMu.Lock() // don't race a seal writing to the current segment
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
	bit, err := s.db.NewIter(&pebble.IterOptions{LowerBound: []byte{prefixBlock}, UpperBound: timeKey(cutoff)})
	if err != nil {
		return err
	}
	for bit.First(); bit.Valid(); bit.Next() {
		m, err := parseBlockMeta(bit.Key(), bit.Value())
		if err == nil && expired[m.seg] {
			batch.Delete(slices.Clone(bit.Key()), nil)
		}
	}
	bit.Close()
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
	s.log.Info("log retention", "deleted_segments", len(expired))
	return nil
}

// Close seals the head and closes everything.
func (s *store) Close() error {
	err := s.Flush()
	s.walMu.Lock()
	err = errors.Join(err, s.wal.close())
	s.walMu.Unlock()
	if s.segFile != nil {
		err = errors.Join(err, s.segFile.Close())
	}
	s.readersMu.Lock()
	for _, f := range s.readers {
		f.Close()
	}
	s.readersMu.Unlock()
	s.enc.Close()
	return errors.Join(err, s.db.Close())
}

// pebbleLogger routes Pebble's logging into slog (quietly).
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
