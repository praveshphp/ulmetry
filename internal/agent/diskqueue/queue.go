// Package diskqueue is a capped, append-only FIFO of byte payloads on disk.
// The agent spills batches here when the server is unreachable (or on
// shutdown) and replays them in order once it is back.
//
// Layout: numbered segment files (00000001.q, …) of records
//
//	[length: uint32 LE][CRC-32C: uint32 LE][tag length: 1 byte][tag][data]
//
// plus a "cursor" file holding the read position (segment + offset). When
// the total size passes the cap, whole oldest segments are dropped.
package diskqueue

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const segmentSize = 16 << 20 // roll to a new segment file after 16 MB

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// Queue is safe for concurrent use.
type Queue struct {
	dir      string
	maxBytes int64

	mu      sync.Mutex
	segs    []int // segment ids, ascending; the last one is being written
	sizes   map[int]int64
	tail    *os.File
	headSeg int
	headOff int64
	dropped int64 // records lost to the size cap (approximate: whole segments)
	readBuf []byte
}

func segName(id int) string { return fmt.Sprintf("%08d.q", id) }

// Open opens (or creates) a queue in dir that holds at most maxBytes.
func Open(dir string, maxBytes int64) (*Queue, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	q := &Queue{dir: dir, maxBytes: maxBytes, sizes: map[int]int64{}}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if s, ok := strings.CutSuffix(e.Name(), ".q"); ok {
			if id, err := strconv.Atoi(s); err == nil {
				info, err := e.Info()
				if err != nil {
					return nil, err
				}
				q.segs = append(q.segs, id)
				q.sizes[id] = info.Size()
			}
		}
	}
	slices.Sort(q.segs)
	q.readCursor()
	next := 1
	if len(q.segs) > 0 {
		next = q.segs[len(q.segs)-1] + 1
	}
	if err := q.openTail(next); err != nil {
		return nil, err
	}
	if q.headSeg == 0 || !slices.Contains(q.segs, q.headSeg) {
		q.headSeg, q.headOff = q.segs[0], 0
	}
	return q, nil
}

func (q *Queue) openTail(id int) error {
	f, err := os.OpenFile(filepath.Join(q.dir, segName(id)), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	q.tail = f
	if !slices.Contains(q.segs, id) {
		q.segs = append(q.segs, id)
		q.sizes[id] = 0
	}
	return nil
}

func (q *Queue) tailID() int { return q.segs[len(q.segs)-1] }

func (q *Queue) total() int64 {
	var n int64
	for _, id := range q.segs {
		n += q.sizes[id]
	}
	return n - q.headOff
}

// Push appends one payload under a tag (the agent uses the ingest path).
func (q *Queue) Push(tag string, data []byte) error {
	if len(tag) > 255 {
		return errors.New("diskqueue: tag too long")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.sizes[q.tailID()] >= segmentSize {
		q.tail.Close()
		if err := q.openTail(q.tailID() + 1); err != nil {
			return err
		}
	}
	rec := make([]byte, 9, 9+len(tag)+len(data))
	rec[8] = byte(len(tag))
	rec = append(rec, tag...)
	rec = append(rec, data...)
	body := rec[8:]
	binary.LittleEndian.PutUint32(rec[0:], uint32(len(body)))
	binary.LittleEndian.PutUint32(rec[4:], crc32.Checksum(body, crcTable))
	if _, err := q.tail.Write(rec); err != nil {
		return err
	}
	q.sizes[q.tailID()] += int64(len(rec))
	q.enforceCap()
	return nil
}

// enforceCap drops the oldest segments while the queue is over its cap.
// The segment being written is never dropped.
func (q *Queue) enforceCap() {
	for q.total() > q.maxBytes && len(q.segs) > 1 {
		old := q.segs[0]
		os.Remove(filepath.Join(q.dir, segName(old)))
		delete(q.sizes, old)
		q.segs = q.segs[1:]
		q.dropped++
		q.headSeg, q.headOff = q.segs[0], 0
		q.writeCursor()
	}
}

// Peek returns the oldest payload without removing it. ok is false when
// the queue is empty. The returned data is valid until the next call.
func (q *Queue) Peek() (tag string, data []byte, ok bool, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		if q.headOff >= q.sizes[q.headSeg] {
			if q.headSeg == q.tailID() {
				return "", nil, false, nil // empty
			}
			q.advanceSegment()
			continue
		}
		tag, data, err := q.readAt(q.headSeg, q.headOff)
		if err != nil {
			// Corrupt or torn record: skip the rest of this segment.
			if q.headSeg == q.tailID() {
				return "", nil, false, nil
			}
			q.advanceSegment()
			continue
		}
		return tag, data, true, nil
	}
}

func (q *Queue) readAt(seg int, off int64) (string, []byte, error) {
	f, err := os.Open(filepath.Join(q.dir, segName(seg)))
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	var hdr [8]byte
	if _, err := f.ReadAt(hdr[:], off); err != nil {
		return "", nil, err
	}
	n := binary.LittleEndian.Uint32(hdr[0:])
	if n == 0 || n > 64<<20 {
		return "", nil, errors.New("diskqueue: bad record length")
	}
	q.readBuf = slices.Grow(q.readBuf[:0], int(n))[:n]
	if _, err := f.ReadAt(q.readBuf, off+8); err != nil && !errors.Is(err, io.EOF) {
		return "", nil, err
	}
	if crc32.Checksum(q.readBuf, crcTable) != binary.LittleEndian.Uint32(hdr[4:]) {
		return "", nil, errors.New("diskqueue: checksum mismatch")
	}
	tl := int(q.readBuf[0])
	if 1+tl > len(q.readBuf) {
		return "", nil, errors.New("diskqueue: bad tag")
	}
	return string(q.readBuf[1 : 1+tl]), q.readBuf[1+tl:], nil
}

// Ack removes the payload last returned by Peek.
func (q *Queue) Ack() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	var hdr [4]byte
	f, err := os.Open(filepath.Join(q.dir, segName(q.headSeg)))
	if err != nil {
		return err
	}
	_, err = f.ReadAt(hdr[:], q.headOff)
	f.Close()
	if err != nil {
		return err
	}
	q.headOff += 8 + int64(binary.LittleEndian.Uint32(hdr[:]))
	return q.writeCursor()
}

func (q *Queue) advanceSegment() {
	old := q.headSeg
	q.segs = slices.DeleteFunc(q.segs, func(id int) bool { return id == old })
	delete(q.sizes, old)
	os.Remove(filepath.Join(q.dir, segName(old)))
	q.headSeg, q.headOff = q.segs[0], 0
	q.writeCursor()
}

// Bytes returns roughly how many bytes are waiting.
func (q *Queue) Bytes() int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.total()
}

// Dropped returns how many segments were discarded because of the cap.
func (q *Queue) Dropped() int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.dropped
}

func (q *Queue) cursorPath() string { return filepath.Join(q.dir, "cursor") }

func (q *Queue) readCursor() {
	b, err := os.ReadFile(q.cursorPath())
	if err != nil || len(b) != 12 {
		return
	}
	q.headSeg = int(binary.LittleEndian.Uint32(b[0:]))
	q.headOff = int64(binary.LittleEndian.Uint64(b[4:]))
}

// writeCursor saves the read position (write to a temp file, then rename,
// so a crash never leaves a half-written cursor).
func (q *Queue) writeCursor() error {
	var b [12]byte
	binary.LittleEndian.PutUint32(b[0:], uint32(q.headSeg))
	binary.LittleEndian.PutUint64(b[4:], uint64(q.headOff))
	tmp := q.cursorPath() + ".tmp"
	if err := os.WriteFile(tmp, b[:], 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, q.cursorPath())
}

// Close closes the queue.
func (q *Queue) Close() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.tail.Close()
}
