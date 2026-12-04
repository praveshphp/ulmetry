package logstore

import (
	"bufio"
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
)

// The WAL holds every record that is in the head but not yet sealed into a
// segment. Each Append writes one record:
//
//	[payload length: uint32 LE][CRC-32C of payload: uint32 LE][payload]
//
// The payload is the records grouped by stream (labels once, then entries).
// Writes go through a buffer that is flushed to the OS when it reaches
// 5 MB and fsynced every second by the store's background loop. When the
// head is sealed, the WAL is rotated and the old files deleted.

var crcTable = crc32.MakeTable(crc32.Castagnoli)

const walBufferSize = 5 << 20

type wal struct {
	dir string
	f   *os.File
	w   *bufio.Writer
	seq int
	buf []byte // reused payload buffer
}

func walName(seq int) string { return fmt.Sprintf("%08d.wal", seq) }

// walFiles returns the WAL file sequence numbers in dir, ascending.
func walFiles(dir string) ([]int, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var seqs []int
	for _, e := range ents {
		if s, ok := strings.CutSuffix(e.Name(), ".wal"); ok {
			if n, err := strconv.Atoi(s); err == nil {
				seqs = append(seqs, n)
			}
		}
	}
	slices.Sort(seqs)
	return seqs, nil
}

// openWAL starts a new WAL file after any existing ones.
func openWAL(dir string) (*wal, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	seqs, err := walFiles(dir)
	if err != nil {
		return nil, err
	}
	next := 1
	if len(seqs) > 0 {
		next = seqs[len(seqs)-1] + 1
	}
	w := &wal{dir: dir}
	return w, w.openFile(next)
}

func (w *wal) openFile(seq int) error {
	f, err := os.OpenFile(filepath.Join(w.dir, walName(seq)), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	w.f, w.seq = f, seq
	w.w = bufio.NewWriterSize(f, walBufferSize)
	return nil
}

// append writes recs as one WAL record (buffered; see sync).
func (w *wal) append(recs []Record) error {
	w.buf = encodeRecords(w.buf[:0], recs)
	var hdr [8]byte
	binary.LittleEndian.PutUint32(hdr[0:], uint32(len(w.buf)))
	binary.LittleEndian.PutUint32(hdr[4:], crc32.Checksum(w.buf, crcTable))
	if _, err := w.w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.w.Write(w.buf)
	return err
}

// sync flushes the buffer and fsyncs the file.
func (w *wal) sync() error {
	if err := w.w.Flush(); err != nil {
		return err
	}
	return w.f.Sync()
}

// rotate closes the current file and starts the next one. It returns the
// sequence numbers that can be deleted once the head they cover is sealed.
func (w *wal) rotate() ([]int, error) {
	if err := w.sync(); err != nil {
		return nil, err
	}
	if err := w.f.Close(); err != nil {
		return nil, err
	}
	old, err := walFiles(w.dir)
	if err != nil {
		return nil, err
	}
	if err := w.openFile(w.seq + 1); err != nil {
		return nil, err
	}
	return old, nil
}

func (w *wal) remove(seqs []int) {
	for _, s := range seqs {
		os.Remove(filepath.Join(w.dir, walName(s)))
	}
}

func (w *wal) close() error {
	if err := w.sync(); err != nil {
		w.f.Close()
		return err
	}
	return w.f.Close()
}

// replayWAL feeds every intact record of every WAL file in dir to fn, in
// order. A torn or corrupt record at the end of a file (a crash mid-write)
// ends that file's replay; everything before it is kept.
func replayWAL(dir string, fn func([]Record)) error {
	seqs, err := walFiles(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, s := range seqs {
		if err := replayFile(filepath.Join(dir, walName(s)), fn); err != nil {
			return err
		}
	}
	return nil
}

func replayFile(path string, fn func([]Record)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	var hdr [8]byte
	var payload []byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return nil // clean end or torn header
		}
		n := binary.LittleEndian.Uint32(hdr[0:])
		if n > 256<<20 {
			return nil // garbage length: treat as torn tail
		}
		payload = slices.Grow(payload[:0], int(n))[:n]
		if _, err := io.ReadFull(r, payload); err != nil {
			return nil
		}
		if crc32.Checksum(payload, crcTable) != binary.LittleEndian.Uint32(hdr[4:]) {
			return nil
		}
		recs, err := decodeRecords(payload)
		if err != nil {
			return nil
		}
		fn(recs)
	}
}

// encodeRecords groups consecutive records of the same stream.
func encodeRecords(b []byte, recs []Record) []byte {
	for i := 0; i < len(recs); {
		j := i + 1
		for j < len(recs) && recs[j].Labels == recs[i].Labels {
			j++
		}
		l := recs[i].Labels
		b = binary.AppendVarint(b, l.HostID)
		b = appendString(b, l.Host)
		b = appendString(b, l.Service)
		b = appendString(b, l.Source)
		b = appendString(b, l.Level)
		b = binary.AppendUvarint(b, uint64(j-i))
		for _, r := range recs[i:j] {
			b = binary.AppendVarint(b, r.Entry.Ts)
			b = appendString(b, r.Entry.Msg)
			b = binary.AppendUvarint(b, uint64(len(r.Entry.Fields)))
			for _, f := range r.Entry.Fields {
				b = appendString(b, f.Key)
				b = appendString(b, f.Value)
			}
		}
		i = j
	}
	return b
}

func decodeRecords(b []byte) ([]Record, error) {
	var out []Record
	str := func() (string, error) {
		v, rest, err := readBytes(b)
		b = rest
		return string(v), err
	}
	for len(b) > 0 {
		var l Labels
		var w int
		l.HostID, w = binary.Varint(b)
		if w <= 0 {
			return nil, errBadBlock
		}
		b = b[w:]
		var err error
		for _, p := range []*string{&l.Host, &l.Service, &l.Source, &l.Level} {
			if *p, err = str(); err != nil {
				return nil, err
			}
		}
		n, w := binary.Uvarint(b)
		if w <= 0 {
			return nil, errBadBlock
		}
		b = b[w:]
		for i := uint64(0); i < n; i++ {
			var e Entry
			e.Ts, w = binary.Varint(b)
			if w <= 0 {
				return nil, errBadBlock
			}
			b = b[w:]
			if e.Msg, err = str(); err != nil {
				return nil, err
			}
			nf, w := binary.Uvarint(b)
			if w <= 0 || nf > 1024 {
				return nil, errBadBlock
			}
			b = b[w:]
			for j := uint64(0); j < nf; j++ {
				var f Field
				if f.Key, err = str(); err != nil {
					return nil, err
				}
				if f.Value, err = str(); err != nil {
					return nil, err
				}
				e.Fields = append(e.Fields, f)
			}
			out = append(out, Record{Labels: l, Entry: e})
		}
	}
	return out, nil
}
