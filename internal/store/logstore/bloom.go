package logstore

import (
	"encoding/binary"
	"errors"

	"github.com/cespare/xxhash/v2"
)

// A bloom filter answers "might this block contain token X?" with no false
// negatives and ~1% false positives at 10 bits per token. Search checks it
// before decompressing a block, so blocks without the searched words are
// skipped at the cost of reading a few KB.
//
// Serialized form: [k: 1 byte][word count: uint32 LE][words: uint64 LE...]

const (
	bloomBitsPerToken = 10
	bloomK            = 7 // optimal for 10 bits/token
)

var errBadBloom = errors.New("logstore: corrupt bloom filter")

type bloomBuilder struct {
	words []uint64
}

func newBloomBuilder(tokens int) *bloomBuilder {
	bits := max(64, tokens*bloomBitsPerToken)
	return &bloomBuilder{words: make([]uint64, (bits+63)/64)}
}

// bloomHashes derives the k bit positions from one 64-bit hash using
// double hashing (h1 + i·h2), which is as good as k independent hashes.
func bloomHashes(h uint64, nbits uint64, fn func(bit uint64)) {
	h1 := h
	h2 := (h >> 33) | 1
	for i := uint64(0); i < bloomK; i++ {
		fn((h1 + i*h2) % nbits)
	}
}

func (b *bloomBuilder) addHash(h uint64) {
	nbits := uint64(len(b.words)) * 64
	bloomHashes(h, nbits, func(bit uint64) { b.words[bit/64] |= 1 << (bit % 64) })
}

func (b *bloomBuilder) marshal() []byte {
	out := make([]byte, 5+8*len(b.words))
	out[0] = bloomK
	binary.LittleEndian.PutUint32(out[1:], uint32(len(b.words)))
	for i, w := range b.words {
		binary.LittleEndian.PutUint64(out[5+8*i:], w)
	}
	return out
}

// bloomView reads a serialized filter in place, without copying it.
type bloomView struct {
	data  []byte
	nbits uint64
}

func parseBloom(data []byte) (bloomView, error) {
	if len(data) < 5 || data[0] != bloomK {
		return bloomView{}, errBadBloom
	}
	n := binary.LittleEndian.Uint32(data[1:])
	if len(data) != 5+8*int(n) || n == 0 {
		return bloomView{}, errBadBloom
	}
	return bloomView{data: data[5:], nbits: uint64(n) * 64}, nil
}

func (v bloomView) mayContainHash(h uint64) bool {
	ok := true
	bloomHashes(h, v.nbits, func(bit uint64) {
		w := binary.LittleEndian.Uint64(v.data[(bit/64)*8:])
		if w&(1<<(bit%64)) == 0 {
			ok = false
		}
	})
	return ok
}

// mayContainAll reports whether every token might be in the block.
func (v bloomView) mayContainAll(tokenHashes []uint64) bool {
	for _, h := range tokenHashes {
		if !v.mayContainHash(h) {
			return false
		}
	}
	return true
}

func hashToken(tok []byte) uint64 { return xxhash.Sum64(tok) }
