package logstore

import "bytes"

// Tokens are maximal runs of letters, digits and '_'. Bytes ≥ 0x80 (UTF-8
// multi-byte characters) count as letters, so non-English words stay whole.
// ASCII letters are lowercased, which makes search case-insensitive for
// ASCII; other scripts match exactly.

func isTokenByte(c byte) bool {
	return c >= 0x80 || c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// maxTokenLen caps very long tokens (base64 blobs, minified JSON): they
// are still searchable by their first 64 bytes, and don't bloat filters.
const maxTokenLen = 64

// forEachToken calls fn with every lowercased token of s. tok is only valid
// during the call. scratch is a reusable buffer; the grown buffer is returned.
func forEachToken(s []byte, scratch []byte, fn func(tok []byte)) []byte {
	i := 0
	for i < len(s) {
		for i < len(s) && !isTokenByte(s[i]) {
			i++
		}
		start := i
		for i < len(s) && isTokenByte(s[i]) {
			i++
		}
		if i > start {
			end := min(i, start+maxTokenLen)
			scratch = scratch[:0]
			for _, c := range s[start:end] {
				scratch = append(scratch, lowerASCII(c))
			}
			fn(scratch)
		}
	}
	return scratch
}

// textQuery is a parsed search string: every word must appear as a whole
// token, and every "quoted phrase" must appear as a case-insensitive
// substring.
type textQuery struct {
	words   [][]byte // lowercased, unique
	phrases [][]byte // lowercased
	// bloomTokens are the tokens a block must (maybe) contain: the words
	// plus the tokens inside phrases.
	bloomTokens [][]byte
}

func (q *textQuery) empty() bool { return len(q.words) == 0 && len(q.phrases) == 0 }

// parseText splits a search string into words and quoted phrases.
func parseText(s string) textQuery {
	var q textQuery
	seen := map[string]bool{}
	addToken := func(tok []byte, isWord bool) {
		if seen[string(tok)] {
			return
		}
		seen[string(tok)] = true
		c := bytes.Clone(tok)
		q.bloomTokens = append(q.bloomTokens, c)
		if isWord {
			q.words = append(q.words, c)
		}
	}
	b := []byte(s)
	var scratch []byte
	for len(b) > 0 {
		if b[0] == '"' {
			end := bytes.IndexByte(b[1:], '"')
			var phrase []byte
			if end < 0 {
				phrase, b = b[1:], nil
			} else {
				phrase, b = b[1:1+end], b[2+end:]
			}
			if len(bytes.TrimSpace(phrase)) == 0 {
				continue
			}
			q.phrases = append(q.phrases, bytes.ToLower(phrase))
			scratch = forEachToken(phrase, scratch, func(tok []byte) { addToken(tok, false) })
			continue
		}
		end := bytes.IndexByte(b, '"')
		var chunk []byte
		if end < 0 {
			chunk, b = b, nil
		} else {
			chunk, b = b[:end], b[end:]
		}
		scratch = forEachToken(chunk, scratch, func(tok []byte) { addToken(tok, true) })
	}
	return q
}

// matcher checks entries against a textQuery. It keeps scratch buffers, so
// use one matcher per goroutine.
type matcher struct {
	q       *textQuery
	found   []bool
	scratch []byte
	lower   []byte
}

func newMatcher(q *textQuery) *matcher {
	return &matcher{q: q, found: make([]bool, len(q.words))}
}

// match reports whether msg (plus field values) satisfies the query.
func (m *matcher) match(msg []byte, fieldValues func(fn func(v []byte))) bool {
	if m.q.empty() {
		return true
	}
	if len(m.q.words) > 0 {
		clear(m.found)
		remaining := len(m.q.words)
		check := func(tok []byte) {
			if remaining == 0 {
				return
			}
			for i, w := range m.q.words {
				if !m.found[i] && bytes.Equal(tok, w) {
					m.found[i] = true
					remaining--
				}
			}
		}
		m.scratch = forEachToken(msg, m.scratch, check)
		if remaining > 0 && fieldValues != nil {
			fieldValues(func(v []byte) { m.scratch = forEachToken(v, m.scratch, check) })
		}
		if remaining > 0 {
			return false
		}
	}
	if len(m.q.phrases) > 0 {
		m.lower = m.lower[:0]
		for _, c := range msg {
			m.lower = append(m.lower, lowerASCII(c))
		}
		for _, p := range m.q.phrases {
			if !bytes.Contains(m.lower, p) {
				return false
			}
		}
	}
	return true
}
