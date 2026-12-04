// Package logstore stores and searches log entries, one store per org under
// <data>/orgs/<org_id>/logs/.
//
// Layout (see docs/PLAN.md, "Log store layout"):
//
//   - New entries go to an in-memory head (searchable immediately) and to a
//     write-ahead log (WAL), so a crash loses nothing that was acknowledged
//     more than ~1 s earlier.
//   - Every 5 minutes, or when the head reaches 32 MB, the head is sealed:
//     each stream's entries become zstd-compressed blocks of ≤1 MB with a
//     bloom filter of their words, appended to a segment file, and indexed
//     in Pebble by (min time, stream). Then the WAL is deleted.
//   - Search reads the index for the time range, skips blocks whose stream
//     or bloom filter can't match, and decompresses only the rest.
package logstore

import (
	"encoding/binary"
	"strconv"

	"github.com/cespare/xxhash/v2"
)

// Labels identify a stream. Every entry belongs to exactly one stream.
// HostID and Host are set by the server from the ingest key + host registry;
// the rest come from the agent.
type Labels struct {
	HostID  int64
	Host    string
	Service string
	Source  string
	Level   string
}

// ID returns the stream's 64-bit identity: a hash of all labels.
func (l Labels) ID() uint64 {
	var b [10]byte
	h := xxhash.New()
	n := binary.PutVarint(b[:], l.HostID)
	h.Write(b[:n])
	for _, s := range [...]string{l.Host, l.Service, l.Source, l.Level} {
		n = binary.PutUvarint(b[:], uint64(len(s)))
		h.Write(b[:n])
		h.WriteString(s)
	}
	return h.Sum64()
}

// Field is one parsed key/value of an entry (e.g. status=500).
type Field struct {
	Key   string
	Value string
}

// Entry is one log line (or multi-line message).
type Entry struct {
	Ts     int64 // Unix nanoseconds
	Msg    string
	Fields []Field
}

// size estimates an entry's encoded size, used for block and head limits.
func (e *Entry) size() int {
	n := 16 + len(e.Msg)
	for _, f := range e.Fields {
		n += 4 + len(f.Key) + len(f.Value)
	}
	return n
}

// Record is an entry together with its stream labels: the unit of ingest.
type Record struct {
	Labels Labels
	Entry  Entry
}

// Hit is one search result.
type Hit struct {
	Labels Labels
	Entry  Entry
	key    orderKey
}

// orderKey orders results newest first. Ties on timestamp are broken by
// stream and a hash of the message so pagination is deterministic.
type orderKey struct {
	ts     int64
	stream uint64
	hash   uint64
}

// less reports whether a sorts after b in result order (i.e. a is older).
func (a orderKey) less(b orderKey) bool {
	if a.ts != b.ts {
		return a.ts < b.ts
	}
	if a.stream != b.stream {
		return a.stream < b.stream
	}
	return a.hash < b.hash
}

func makeOrderKey(ts int64, stream uint64, msg []byte) orderKey {
	return orderKey{ts: ts, stream: stream, hash: xxhash.Sum64(msg)}
}

// encodeCursor / decodeCursor turn the last hit's order key into an opaque
// pagination token.
func encodeCursor(k orderKey) string {
	return strconv.FormatInt(k.ts, 36) + "." + strconv.FormatUint(k.stream, 36) + "." + strconv.FormatUint(k.hash, 36)
}

func decodeCursor(s string) (orderKey, bool) {
	var parts [3]string
	n := 0
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '.' {
			if n == 3 {
				return orderKey{}, false
			}
			parts[n] = s[start:i]
			n++
			start = i + 1
		}
	}
	if n != 3 {
		return orderKey{}, false
	}
	ts, err1 := strconv.ParseInt(parts[0], 36, 64)
	st, err2 := strconv.ParseUint(parts[1], 36, 64)
	h, err3 := strconv.ParseUint(parts[2], 36, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return orderKey{}, false
	}
	return orderKey{ts, st, h}, true
}
