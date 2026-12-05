// Package scrub removes personal data and secrets from log lines and span
// attributes at ingest, before anything is stored: email addresses, IP
// addresses, tokens and keys, and card numbers. Each org chooses which.
//
// It runs on every ingested log line, so it is a set of hand-written
// single-pass scanners (no regular expressions) that return the input
// string unchanged, without allocating, when nothing matches.
package scrub

import "strings"

// Flags select what is scrubbed (stored per org as a bit mask).
const (
	Emails = 1 << iota // name@example.com
	IPs                // 203.0.113.7, 2001:db8::1
	Tokens             // Bearer/Basic credentials, JWTs, API keys, password=… values, long hex strings
	Cards              // payment card numbers (checked with the Luhn checksum)

	All = Emails | IPs | Tokens | Cards
	// SaaSDefault is what new orgs on a SaaS server start with.
	SaaSDefault = Emails | Tokens
)

// Replacement text per kind.
const (
	emailMark = "[email]"
	ipMark    = "[ip]"
	tokenMark = "[token]"
	cardMark  = "[card]"
)

// span is a range [start, end) of the input to replace with mark.
type span struct {
	start, end int
	mark       string
}

// String returns s with the kinds in flags replaced by markers such as
// "[email]". When nothing matches, s itself is returned.
func String(s string, flags int) string {
	if flags == 0 || len(s) < 4 {
		return s
	}
	// Up to 8 matches live on the stack; more spill to the heap.
	var arr [8]span
	spans := arr[:0]
	if flags&Emails != 0 {
		spans = findEmails(s, spans)
	}
	if flags&Tokens != 0 {
		spans = findTokens(s, spans)
	}
	if flags&IPs != 0 {
		spans = findIPs(s, spans)
	}
	if flags&Cards != 0 {
		spans = findCards(s, spans)
	}
	if len(spans) == 0 {
		return s
	}
	return replace(s, spans)
}

// replace builds the output, skipping spans that overlap an earlier one.
func replace(s string, spans []span) string {
	// Insertion sort by start (there are only a few spans).
	for i := 1; i < len(spans); i++ {
		for j := i; j > 0 && spans[j].start < spans[j-1].start; j-- {
			spans[j], spans[j-1] = spans[j-1], spans[j]
		}
	}
	out := make([]byte, 0, len(s))
	pos := 0
	for _, sp := range spans {
		if sp.start < pos {
			continue // overlaps a match already replaced
		}
		out = append(out, s[pos:sp.start]...)
		out = append(out, sp.mark...)
		pos = sp.end
	}
	out = append(out, s[pos:]...)
	return string(out)
}

// ---- character classes ----

// Character classes come from one 256-entry table: a lookup per byte is
// much cheaper than a chain of comparisons on this hot path.
const (
	cDigit  = 1 << iota // 0-9
	cAlpha              // a-z A-Z
	cHex                // 0-9 a-f A-F
	cLocal              // email local part: alnum . _ % + -
	cDomain             // domain name: alnum . -
	cToken              // tokens and keys (base64, base64url, hex): alnum _ - . ~ + / =
)

var class [256]uint8

func init() {
	for c := 0; c < 256; c++ {
		b := byte(c)
		var f uint8
		switch {
		case b >= '0' && b <= '9':
			f = cDigit | cHex
		case b >= 'a' && b <= 'f', b >= 'A' && b <= 'F':
			f = cAlpha | cHex
		case b >= 'g' && b <= 'z', b >= 'G' && b <= 'Z':
			f = cAlpha
		}
		if f&(cDigit|cAlpha) != 0 {
			f |= cLocal | cDomain | cToken
		}
		switch b {
		case '.':
			f |= cLocal | cDomain | cToken
		case '-':
			f |= cLocal | cDomain | cToken
		case '_':
			f |= cLocal | cToken
		case '%':
			f |= cLocal
		case '+':
			f |= cLocal | cToken
		case '~', '/', '=':
			f |= cToken
		}
		class[c] = f
	}
}

func isDigit(c byte) bool      { return class[c]&cDigit != 0 }
func isAlpha(c byte) bool      { return class[c]&cAlpha != 0 }
func isAlnum(c byte) bool      { return class[c]&(cDigit|cAlpha) != 0 }
func isHex(c byte) bool        { return class[c]&cHex != 0 }
func isLocalChar(c byte) bool  { return class[c]&cLocal != 0 }
func isDomainChar(c byte) bool { return class[c]&cDomain != 0 }
func isTokenChar(c byte) bool  { return class[c]&cToken != 0 }

// ---- emails ----

func findEmails(s string, out []span) []span {
	for i := 0; i < len(s); i++ {
		// IndexByte is vectorised: jump straight to the next '@'.
		at := strings.IndexByte(s[i:], '@')
		if at < 0 {
			break
		}
		i += at
		start := i
		for start > 0 && isLocalChar(s[start-1]) {
			start--
		}
		end := i + 1
		lastDot := -1
		for end < len(s) && isDomainChar(s[end]) {
			if s[end] == '.' {
				lastDot = end
			}
			end++
		}
		// A trailing dot ends the sentence, not the domain.
		for end > i+1 && s[end-1] == '.' {
			end--
			lastDot = -1
			for k := end - 1; k > i; k-- {
				if s[k] == '.' {
					lastDot = k
					break
				}
			}
		}
		// Need a local part and a domain with a TLD of 2+ letters.
		if start == i || lastDot < 0 || lastDot == i+1 || end-lastDot-1 < 2 {
			continue
		}
		tldOK := true
		for k := lastDot + 1; k < end; k++ {
			if !isAlpha(s[k]) {
				tldOK = false
				break
			}
		}
		if !tldOK {
			continue
		}
		out = append(out, span{start, end, emailMark})
		i = end - 1
	}
	return out
}

// ---- IP addresses ----

func findIPs(s string, out []span) []span {
	// The loop visits word starts only: after a failed match it skips the
	// rest of the word ([alnum.]*), which is the hot path.
	i := 0
	for i < len(s) {
		c := s[i]
		if isDigit(c) {
			if end := ipv4At(s, i); end > 0 {
				out = append(out, span{i, end, ipMark})
				i = end
				continue
			}
		}
		// IPv6 needs a colon within its first 5 characters: check that
		// before the full parse, since most words start with a hex letter.
		// It never starts right after a colon (that would be inside one);
		// IPv4 may (addr:10.0.0.1).
		if (isHex(c) || c == ':') && (i == 0 || s[i-1] != ':') && colonSoon(s, i) {
			if end := ipv6At(s, i); end > 0 {
				out = append(out, span{i, end, ipMark})
				i = end
				continue
			}
		}
		if isAlnum(c) || c == '.' {
			for i < len(s) && (isAlnum(s[i]) || s[i] == '.') {
				i++
			}
		} else {
			i++
		}
	}
	return out
}

// ipv4At returns the end of a dotted-quad IPv4 address starting at i, or 0.
func ipv4At(s string, i int) int {
	pos := i
	for part := 0; part < 4; part++ {
		if part > 0 {
			if pos >= len(s) || s[pos] != '.' {
				return 0
			}
			pos++
		}
		n, digits := 0, 0
		for pos < len(s) && isDigit(s[pos]) && digits < 4 {
			n = n*10 + int(s[pos]-'0')
			pos++
			digits++
		}
		if digits == 0 || digits > 3 || n > 255 {
			return 0
		}
	}
	// "1.2.3.4.5" or "1.2.3.4a" are something else (versions, names).
	if pos < len(s) && (isAlnum(s[pos]) || s[pos] == '.' && pos+1 < len(s) && isDigit(s[pos+1])) {
		return 0
	}
	return pos
}

// ipv6At returns the end of an IPv6 address starting at i, or 0. To avoid
// matching times (12:30:45), MAC addresses and names such as Foo::bar, it
// needs either all 8 groups or a "::", and at least one decimal digit.
func ipv6At(s string, i int) int {
	pos, groups, colons, glen := i, 0, 0, 0
	double, digit := false, false
	for pos < len(s) {
		c := s[pos]
		switch {
		case isHex(c):
			glen++
			if glen > 4 {
				return 0
			}
			if glen == 1 {
				groups++
			}
			if isDigit(c) {
				digit = true
			}
		case c == ':':
			if pos+1 < len(s) && s[pos+1] == ':' {
				if double {
					return 0 // only one "::" allowed
				}
				double = true
				colons++
				pos++
			}
			colons++
			glen = 0
		default:
			goto done
		}
		pos++
	}
done:
	end := pos
	// A single trailing colon belongs to the text ("addr 2001:db8::1: ok").
	if end > i && s[end-1] == ':' && !(end-2 >= i && s[end-2] == ':') {
		end--
		colons--
	}
	if end < len(s) && (isAlnum(s[end]) || s[end] == '.') {
		return 0
	}
	if !digit || groups > 8 || colons > 7 {
		return 0
	}
	if !(groups == 8 && colons == 7 && !double) && !(double && groups >= 1) {
		return 0
	}
	return end
}

// ---- tokens and keys ----

// keyPrefixes start well-known API keys and tokens; a match also needs 16
// or more token characters after the prefix.
var keyPrefixes = []string{
	"sk_live_", "sk_test_", "rk_live_", "rk_test_", "whsec_", // Stripe
	"ulm_", "ulmp_", // Ulmetry
	"ghp_", "gho_", "ghu_", "ghs_", "github_pat_", // GitHub
	"xoxb-", "xoxp-", "xoxa-", // Slack
	"glpat-",       // GitLab
	"AKIA", "ASIA", // AWS access key ids
	"AIza",           // Google API keys
	"SG.",            // SendGrid
	"sk-ant-", "sk-", // AI provider keys
}

// prefixesByFirst groups keyPrefixes by their first byte, so most word
// starts are rejected with one table lookup.
var prefixesByFirst [256][]string

func init() {
	for _, p := range keyPrefixes {
		prefixesByFirst[p[0]] = append(prefixesByFirst[p[0]], p)
	}
}

// secretKeys are field names whose value is a secret in key=value or
// "key": "value" text. Matched as a suffix, case-insensitively, so
// db_password and X-Api-Key count too.
var secretKeys = []string{"password", "passwd", "pwd", "secret", "token", "apikey", "api_key", "api-key",
	"access_key", "private_key", "client_secret", "auth_token"}

func findTokens(s string, out []span) []span {
	// The loop visits separators and word starts; inside a word it skips
	// ahead, stopping at '=' so key=value pairs are seen.
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == '=' || c == ':':
			if end, vs := secretValueAt(s, i); end > 0 {
				out = append(out, span{vs, end, tokenMark})
				i = end
			} else {
				i++
			}
			continue
		case c == ' ':
			// "Bearer xyz", "Basic xyz" (authorization headers).
			if i >= 5 {
				if w := s[max(0, i-6):i]; hasSuffixFold(w, "bearer") || hasSuffixFold(w, "basic") {
					if end := tokenRun(s, i+1); end-(i+1) >= 8 {
						out = append(out, span{i + 1, end, tokenMark})
						i = end
						continue
					}
				}
			}
			i++
			continue
		case !isTokenChar(c):
			i++
			continue
		}
		// A word start.
		if c == 'e' && hasPrefix(s[i:], "eyJ") {
			if end := jwtAt(s, i); end > 0 {
				out = append(out, span{i, end, tokenMark})
				i = end
				continue
			}
		}
		if end := prefixedKeyAt(s, i); end > 0 {
			out = append(out, span{i, end, tokenMark})
			i = end
			continue
		}
		if isHex(c) {
			// 40+ hex characters: SHA-1/SHA-256 shaped secrets. Trace IDs
			// (32) and span IDs (16) are shorter and stay readable.
			end := i
			for end < len(s) && isHex(s[end]) {
				end++
			}
			if end-i >= 40 && (end == len(s) || !isTokenChar(s[end])) {
				out = append(out, span{i, end, tokenMark})
				i = end
				continue
			}
		}
		i++
		for i < len(s) && isTokenChar(s[i]) && s[i] != '=' {
			i++
		}
	}
	return out
}

// tokenRun returns the end of the token characters starting at i.
func tokenRun(s string, i int) int {
	for i < len(s) && isTokenChar(s[i]) {
		i++
	}
	return i
}

// jwtAt matches header.payload.signature starting with "eyJ".
func jwtAt(s string, i int) int {
	pos, dots := i, 0
	for pos < len(s) {
		c := s[pos]
		if c == '.' {
			dots++
			if dots > 2 {
				break
			}
		} else if !(isAlnum(c) || c == '_' || c == '-') {
			break
		}
		pos++
	}
	if dots < 2 || pos-i < 20 {
		return 0
	}
	return pos
}

// prefixedKeyAt matches a well-known key prefix followed by 16+ characters.
func prefixedKeyAt(s string, i int) int {
	for _, p := range prefixesByFirst[s[i]] {
		if !hasPrefix(s[i:], p) {
			continue
		}
		end := i + len(p)
		for end < len(s) && (isAlnum(s[end]) || s[end] == '_' || s[end] == '-') {
			end++
		}
		if end-i-len(p) >= 16 {
			return end
		}
	}
	return 0
}

// secretValueAt handles password=…, token: …, "api_key": "…" around the
// separator at i. It returns the value's end and start, or 0.
func secretValueAt(s string, i int) (end, start int) {
	// The key: letters, digits, '_' and '-' before the separator, maybe
	// after a closing quote.
	k := i
	if k > 0 && (s[k-1] == '"' || s[k-1] == '\'') {
		k--
	}
	keyEnd := k
	for k > 0 && (isAlnum(s[k-1]) || s[k-1] == '_' || s[k-1] == '-') {
		k--
	}
	key := s[k:keyEnd]
	if len(key) < 3 || !isSecretKey(key) {
		return 0, 0
	}
	// The value: after spaces and an optional opening quote, up to a
	// delimiter.
	v := i + 1
	for v < len(s) && s[v] == ' ' {
		v++
	}
	quote := byte(0)
	if v < len(s) && (s[v] == '"' || s[v] == '\'') {
		quote = s[v]
		v++
	}
	e := v
	for e < len(s) {
		c := s[e]
		if quote != 0 {
			if c == quote {
				break
			}
		} else if c == ' ' || c == '&' || c == ',' || c == ';' || c == '}' || c == ']' || c == '"' || c == '\'' || c == '\n' || c == '\t' {
			break
		}
		e++
	}
	if e == v {
		return 0, 0
	}
	return e, v
}

func isSecretKey(key string) bool {
	for _, sk := range secretKeys {
		if hasSuffixFold(key, sk) {
			return true
		}
	}
	return false
}

// ---- card numbers ----

// findCards matches 13–19 digits, optionally in groups split by single
// spaces or dashes, that start with 2–6 (card networks; this also skips
// Unix timestamps, which start with 1) and pass the Luhn checksum.
func findCards(s string, out []span) []span {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '2' || c > '6' || (i > 0 && (isAlnum(s[i-1]) || s[i-1] == '.' || s[i-1] == '-')) {
			continue
		}
		var digits [19]byte
		n, pos, lastDigit := 0, i, i
		firstGroup, separated := 0, false
		for pos < len(s) && n < 20 {
			d := s[pos]
			if isDigit(d) {
				if n == 19 {
					n = 20 // too long
					break
				}
				digits[n] = d - '0'
				n++
				lastDigit = pos
				if !separated {
					firstGroup++
				}
			} else if (d == ' ' || d == '-') && pos+1 < len(s) && isDigit(s[pos+1]) && isDigit(s[pos-1]) {
				separated = true // a single separator between digits
			} else {
				break
			}
			pos++
		}
		end := lastDigit + 1
		// Grouped numbers start with a group of 4 (4111 1111 …, Amex 3782 822463 …),
		// which keeps lists like "200 300 400 500 600" out.
		if n < 13 || n > 19 || (separated && firstGroup != 4) ||
			(end < len(s) && (isAlnum(s[end]) || s[end] == '.' && end+1 < len(s) && isDigit(s[end+1]))) {
			// Skip the rest of this digit run so it isn't re-tested from inside.
			for i+1 < len(s) && isDigit(s[i+1]) {
				i++
			}
			continue
		}
		if luhn(digits[:n]) {
			out = append(out, span{i, end, cardMark})
			i = end - 1
		}
	}
	return out
}

// luhn checks the Luhn (mod 10) checksum.
func luhn(d []byte) bool {
	sum := 0
	double := false
	for i := len(d) - 1; i >= 0; i-- {
		v := int(d[i])
		if double {
			v *= 2
			if v > 9 {
				v -= 9
			}
		}
		sum += v
		double = !double
	}
	return sum%10 == 0
}

// ---- small helpers ----

func hasPrefix(s, p string) bool { return len(s) >= len(p) && s[:len(p)] == p }

func hasSuffixFold(s, suffix string) bool {
	if len(s) < len(suffix) {
		return false
	}
	s = s[len(s)-len(suffix):]
	for i := 0; i < len(s); i++ {
		a, b := s[i], suffix[i]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

// colonSoon reports whether a ':' is among the 5 bytes from i, with only
// hex digits before it.
func colonSoon(s string, i int) bool {
	for k := i; k < len(s) && k < i+5; k++ {
		if s[k] == ':' {
			return true
		}
		if !isHex(s[k]) {
			return false
		}
	}
	return false
}
