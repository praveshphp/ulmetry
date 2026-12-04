package logstore

import (
	"encoding/binary"
	"errors"
)

// Block encoding (before zstd), entries sorted by time ascending:
//
//	uvarint count
//	per entry: uvarint (ts - minTs), uvarint len(msg), msg,
//	           uvarint nfields, per field: uvarint len(k), k, uvarint len(v), v
//
// Varints keep small numbers small; the time delta from the block's first
// entry is usually a few bytes.

var errBadBlock = errors.New("logstore: corrupt block")

func appendString(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

// encodeBlock appends the encoding of entries (sorted, all ≥ minTs) to dst.
func encodeBlock(dst []byte, minTs int64, entries []Entry) []byte {
	dst = binary.AppendUvarint(dst, uint64(len(entries)))
	for i := range entries {
		e := &entries[i]
		dst = binary.AppendUvarint(dst, uint64(e.Ts-minTs))
		dst = appendString(dst, e.Msg)
		dst = binary.AppendUvarint(dst, uint64(len(e.Fields)))
		for _, f := range e.Fields {
			dst = appendString(dst, f.Key)
			dst = appendString(dst, f.Value)
		}
	}
	return dst
}

// entryView is a decoded entry whose byte slices point into the block
// buffer: valid only during the decode callback. Call toEntry to keep it.
type entryView struct {
	ts     int64
	msg    []byte
	fields []byte // raw encoded fields, parsed on demand
	nf     int
}

// forEachFieldValue calls fn with every field value (for text matching).
func (v *entryView) forEachFieldValue(fn func(val []byte)) {
	b := v.fields
	for i := 0; i < v.nf; i++ {
		var k, val []byte
		k, b, _ = readBytes(b)
		_ = k
		val, b, _ = readBytes(b)
		fn(val)
	}
}

func (v *entryView) toEntry() Entry {
	e := Entry{Ts: v.ts, Msg: string(v.msg)}
	if v.nf > 0 {
		e.Fields = make([]Field, 0, v.nf)
		b := v.fields
		for i := 0; i < v.nf; i++ {
			var k, val []byte
			k, b, _ = readBytes(b)
			val, b, _ = readBytes(b)
			e.Fields = append(e.Fields, Field{Key: string(k), Value: string(val)})
		}
	}
	return e
}

func readBytes(b []byte) (val, rest []byte, err error) {
	n, w := binary.Uvarint(b)
	if w <= 0 || uint64(len(b)-w) < n {
		return nil, nil, errBadBlock
	}
	return b[w : w+int(n)], b[w+int(n):], nil
}

// decodeBlock calls fn for each entry; fn returns false to stop early.
func decodeBlock(data []byte, minTs int64, fn func(v *entryView) bool) error {
	count, w := binary.Uvarint(data)
	if w <= 0 {
		return errBadBlock
	}
	b := data[w:]
	var v entryView
	for i := uint64(0); i < count; i++ {
		d, w := binary.Uvarint(b)
		if w <= 0 {
			return errBadBlock
		}
		b = b[w:]
		v.ts = minTs + int64(d)
		var err error
		if v.msg, b, err = readBytes(b); err != nil {
			return err
		}
		nf, w := binary.Uvarint(b)
		if w <= 0 || nf > 1024 {
			return errBadBlock
		}
		b = b[w:]
		start := b
		for j := uint64(0); j < nf; j++ {
			if _, b, err = readBytes(b); err != nil {
				return err
			}
			if _, b, err = readBytes(b); err != nil {
				return err
			}
		}
		v.fields = start[:len(start)-len(b)]
		v.nf = int(nf)
		if !fn(&v) {
			return nil
		}
	}
	return nil
}
