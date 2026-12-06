// Package logs collects log lines from files and Docker containers, parses
// them (access logs, PHP errors, JSON, plain text) and hands entries to the
// shipper.
package logs

import (
	"bytes"
	"strconv"
	"strings"
	"sync"
	"time"

	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// Parser names accepted in the config.
const (
	ParserAuto   = "auto"
	ParserAccess = "access" // Nginx / OpenLiteSpeed / Apache combined format
	ParserPHP    = "php"    // PHP error log (joins stack traces)
	ParserJSON   = "json"
	ParserPlain  = "plain"
)

// ValidParser reports whether name is a known parser.
func ValidParser(name string) bool {
	switch name {
	case "", ParserAuto, ParserAccess, ParserPHP, ParserJSON, ParserPlain:
		return true
	}
	return false
}

// parsed is the result of parsing one line.
type parsed struct {
	ts     time.Time // zero = not found in the line
	level  string
	msg    string
	fields []*pb.Label
}

// parseLine parses one line with the named parser.
func parseLine(parser string, line []byte) parsed {
	switch parser {
	case ParserAccess:
		if p, ok := parseAccess(line); ok {
			return p
		}
	case ParserPHP:
		if p, ok := parsePHP(line); ok {
			return p
		}
	case ParserJSON:
		if p, ok := parseJSON(line); ok {
			return p
		}
	case ParserPlain:
	default: // auto: sniff the format
		switch {
		case len(line) > 0 && line[0] == '{':
			if p, ok := parseJSON(line); ok {
				return p
			}
		case bytes.Contains(line, []byte(`] "`)) && bytes.Contains(line, []byte(" HTTP/")):
			if p, ok := parseAccess(line); ok {
				return p
			}
		case isPHPStart(line):
			if p, ok := parsePHP(line); ok {
				return p
			}
		}
	}
	return parsed{msg: string(line), level: guessLevel(line)}
}

// startsEntry reports whether line begins a new entry for parser. Lines
// that don't (PHP stack trace lines) are appended to the previous entry.
func startsEntry(parser string, line []byte) bool {
	if parser == ParserPHP {
		return isPHPStart(line)
	}
	return true
}

// ---- access log ----
//
// 203.0.113.9 - - [04/Dec/2026:10:00:00 +0000] "GET /shop?id=1 HTTP/1.1" 200 5123 "https://ref/" "Mozilla/5.0" 0.123
//
// Nginx, OpenLiteSpeed/LiteSpeed and Apache write this "combined" format;
// Apache's "common" format stops after the byte count, and its
// "vhost_combined" format starts with "example.com:443 " before the IP.
//
// Anything after the user agent (or after the byte count, without one) is
// checked for a request time:
//   - Nginx $request_time: a number with a dot, in seconds ("0.123"), also
//     as "rt=0.123", "request_time=0.123" or "urt=0.123";
//   - Apache and LiteSpeed %D: a whole number of microseconds ("123456"),
//     as the only number there, or labelled "us=123456" / "D=123456";
//   - milliseconds, labelled "ms=123".

const accessTimeLayout = "02/Jan/2006:15:04:05 -0700"

func parseAccess(line []byte) (parsed, bool) {
	s := string(line)
	p := parsed{msg: s}
	sp := strings.IndexByte(s, ' ')
	open := strings.IndexByte(s, '[')
	closeB := strings.IndexByte(s, ']')
	if sp <= 0 || open < 0 || closeB < open {
		return p, false
	}
	ip := s[:sp]
	// vhost_combined: "host:port ip ident user [time]".
	var vhost string
	if head := strings.Fields(s[:open]); len(head) == 4 && strings.Contains(head[0], ":") {
		vhost, _, _ = strings.Cut(head[0], ":")
		ip = head[1]
	}
	if t, err := time.Parse(accessTimeLayout, s[open+1:closeB]); err == nil {
		p.ts = t
	}
	rest := s[closeB+1:]
	req, rest, ok := quoted(rest)
	if !ok {
		return p, false
	}
	method, path, _ := strings.Cut(req, " ")
	if i := strings.LastIndex(path, " HTTP/"); i >= 0 {
		path = path[:i]
	}
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return p, false
	}
	status, err := strconv.Atoi(fields[0])
	if err != nil || status < 100 || status > 999 {
		return p, false
	}
	p.fields = []*pb.Label{
		{Name: "client_ip", Value: ip},
		{Name: "method", Value: method},
		{Name: "path", Value: path},
		{Name: "status", Value: fields[0]},
		{Name: "bytes", Value: fields[1]},
	}
	if vhost != "" {
		p.fields = append(p.fields, &pb.Label{Name: "vhost", Value: vhost})
	}
	// Referer, user agent, then optional extras (the common format has
	// neither: extras follow the byte count).
	after := rest[strings.Index(rest, fields[1])+len(fields[1]):]
	extra := after
	if ref, more, ok := quoted(after); ok {
		extra = ""
		if ref != "-" && ref != "" {
			p.fields = append(p.fields, &pb.Label{Name: "referer", Value: ref})
		}
		if ua, tail, ok := quoted(more); ok {
			p.fields = append(p.fields, &pb.Label{Name: "user_agent", Value: ua})
			extra = tail
		}
	}
	if ms, ok := requestTimeMs(extra); ok {
		p.fields = append(p.fields, &pb.Label{Name: "duration_ms", Value: ms})
	}
	switch {
	case status >= 500:
		p.level = "error"
	case status >= 400:
		p.level = "warn"
	default:
		p.level = "info"
	}
	return p, true
}

// quoted returns the next "double-quoted" string in s and what follows.
func quoted(s string) (val, rest string, ok bool) {
	start := strings.IndexByte(s, '"')
	if start < 0 {
		return "", s, false
	}
	for i := start + 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++ // skip escaped character
		case '"':
			return s[start+1 : i], s[i+1:], true
		}
	}
	return "", s, false
}

// requestTimeMs finds the request time in the extras after the standard
// fields and returns it in milliseconds (see the formats above).
func requestTimeMs(extra string) (string, bool) {
	const maxSec = 86400 // anything longer is not a request time
	ms := func(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }
	// Whole numbers seen: how many, and the last one (no slice, so no
	// allocation per log line).
	ints, lastInt := 0, ""
	for _, tok := range strings.Fields(extra) {
		tok = strings.Trim(tok, `"`)
		// Labelled values first: the label says the unit.
		if v, ok := cutNumber(tok, "us=", "D="); ok && v < maxSec*1e6 {
			return ms(v / 1000), true
		}
		if v, ok := cutNumber(tok, "ms="); ok && v < maxSec*1e3 {
			return ms(v), true
		}
		for _, prefix := range []string{"rt=", "request_time=", "urt="} {
			tok = strings.TrimPrefix(tok, prefix)
		}
		if strings.Contains(tok, ".") { // seconds with a fraction (Nginx)
			if sec, err := strconv.ParseFloat(tok, 64); err == nil && sec >= 0 && sec < maxSec {
				return ms(sec * 1000), true
			}
			continue
		}
		if _, err := strconv.ParseUint(tok, 10, 64); err == nil {
			ints, lastInt = ints+1, tok
		}
	}
	// One whole number and nothing else to go by: Apache/LiteSpeed %D, in
	// microseconds. Several whole numbers are ambiguous, so none is used.
	if ints == 1 {
		if us, err := strconv.ParseFloat(lastInt, 64); err == nil && us < maxSec*1e6 {
			return ms(us / 1000), true
		}
	}
	return "", false
}

// cutNumber returns the number after any of the prefixes in tok.
func cutNumber(tok string, prefixes ...string) (float64, bool) {
	for _, p := range prefixes {
		if v, ok := strings.CutPrefix(tok, p); ok {
			f, err := strconv.ParseFloat(v, 64)
			return f, err == nil && f >= 0
		}
	}
	return 0, false
}

// ---- PHP error log ----
//
// [04-Dec-2026 10:00:00 UTC] PHP Fatal error:  Uncaught Error: ... in /var/www/x.php on line 12
// Stack trace lines that follow (not starting with "[<digit>") are joined.

func isPHPStart(line []byte) bool {
	return len(line) > 2 && line[0] == '[' && line[1] >= '0' && line[1] <= '9' && bytes.Contains(line, []byte("] "))
}

var phpLevels = []struct{ prefix, level string }{
	{"PHP Fatal error", "error"},
	{"PHP Parse error", "error"},
	{"PHP Recoverable fatal error", "error"},
	{"PHP Catchable fatal error", "error"},
	{"PHP Warning", "warn"},
	{"PHP Notice", "info"},
	{"PHP Deprecated", "info"},
	{"PHP Strict Standards", "info"},
}

func parsePHP(line []byte) (parsed, bool) {
	s := string(line)
	end := strings.Index(s, "] ")
	if !isPHPStart(line) || end < 0 {
		return parsed{msg: s}, false
	}
	p := parsed{msg: s[end+2:]}
	p.ts = parsePHPTime(s[1:end])
	for _, l := range phpLevels {
		if strings.HasPrefix(p.msg, l.prefix) {
			p.level = l.level
			p.fields = append(p.fields, &pb.Label{Name: "php_level", Value: strings.TrimPrefix(l.prefix, "PHP ")})
			break
		}
	}
	if p.level == "" {
		p.level = guessLevel(line)
	}
	// "... in /path/file.php on line 12"
	if i := strings.LastIndex(p.msg, " in /"); i >= 0 {
		loc := p.msg[i+4:]
		if file, ln, ok := strings.Cut(loc, " on line "); ok {
			ln = strings.TrimRight(ln, ". \n")
			if _, err := strconv.Atoi(ln); err == nil {
				p.fields = append(p.fields, &pb.Label{Name: "file", Value: file}, &pb.Label{Name: "line", Value: ln})
			}
		}
	}
	return p, true
}

var (
	zoneMu    sync.Mutex
	zoneCache = map[string]*time.Location{}
)

// parsePHPTime parses "04-Dec-2026 10:00:00 UTC". PHP prints the zone from
// date.timezone, which may be an abbreviation (UTC) or an IANA name
// (Europe/Berlin); IANA names are loaded once and cached.
func parsePHPTime(s string) time.Time {
	date, zone, ok := strings.Cut(s, " ")
	if !ok {
		return time.Time{}
	}
	clock, zone, _ := strings.Cut(zone, " ")
	loc := time.UTC
	if zone != "" && zone != "UTC" {
		zoneMu.Lock()
		l, ok := zoneCache[zone]
		if !ok {
			l, _ = time.LoadLocation(zone) // nil if unknown → UTC
			zoneCache[zone] = l
		}
		zoneMu.Unlock()
		if l != nil {
			loc = l
		}
	}
	t, err := time.ParseInLocation("02-Jan-2006 15:04:05", date+" "+clock, loc)
	if err != nil {
		return time.Time{}
	}
	return t
}

// ---- JSON lines ----
//
// A flat scanner for one-object-per-line logs: top-level string, number
// and boolean values become fields; nested objects and arrays are skipped.
// It avoids encoding/json's reflection, since a busy app can log thousands
// of lines per second.

var (
	jsonMsgKeys   = []string{"message", "msg", "log", "text"}
	jsonLevelKeys = []string{"level", "severity", "lvl", "loglevel", "log.level"}
	jsonTimeKeys  = []string{"time", "timestamp", "ts", "@timestamp", "datetime"}
)

func parseJSON(line []byte) (parsed, bool) {
	kv, ok := scanFlatJSON(line)
	if !ok {
		return parsed{msg: string(line)}, false
	}
	p := parsed{}
	used := map[string]bool{}
	take := func(keys []string) string {
		for _, k := range keys {
			if v, ok := kv[k]; ok {
				used[k] = true
				return v
			}
		}
		return ""
	}
	p.msg = take(jsonMsgKeys)
	p.level = strings.ToLower(take(jsonLevelKeys))
	if ts := take(jsonTimeKeys); ts != "" {
		p.ts = parseAnyTime(ts)
	}
	if p.msg == "" {
		p.msg = string(line) // no message key: keep the whole object
	}
	for k, v := range kv {
		if !used[k] && len(p.fields) < 30 {
			p.fields = append(p.fields, &pb.Label{Name: k, Value: v})
		}
	}
	return p, true
}

// parseAnyTime accepts RFC 3339 or Unix seconds / milliseconds.
func parseAnyTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		switch {
		case f > 1e17: // nanoseconds
			return time.Unix(0, int64(f))
		case f > 1e11: // milliseconds
			return time.UnixMilli(int64(f))
		case f > 1e8: // seconds
			sec := int64(f)
			return time.Unix(sec, int64((f-float64(sec))*1e9))
		}
	}
	return time.Time{}
}

// scanFlatJSON returns the top-level scalar values of a JSON object.
func scanFlatJSON(b []byte) (map[string]string, bool) {
	b = bytes.TrimSpace(b)
	if len(b) < 2 || b[0] != '{' || b[len(b)-1] != '}' {
		return nil, false
	}
	out := map[string]string{}
	i := 1
	skipWS := func() {
		for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
			i++
		}
	}
	for {
		skipWS()
		if i >= len(b) {
			return nil, false
		}
		if b[i] == '}' {
			return out, true
		}
		if b[i] != '"' {
			return nil, false
		}
		key, n, ok := jsonString(b[i:])
		if !ok {
			return nil, false
		}
		i += n
		skipWS()
		if i >= len(b) || b[i] != ':' {
			return nil, false
		}
		i++
		skipWS()
		if i >= len(b) {
			return nil, false
		}
		switch c := b[i]; {
		case c == '"':
			v, n, ok := jsonString(b[i:])
			if !ok {
				return nil, false
			}
			out[key] = v
			i += n
		case c == '{' || c == '[':
			n, ok := skipNested(b[i:])
			if !ok {
				return nil, false
			}
			i += n
		default: // number, true, false, null
			start := i
			for i < len(b) && b[i] != ',' && b[i] != '}' && b[i] != ' ' {
				i++
			}
			if v := string(b[start:i]); v != "null" {
				out[key] = v
			}
		}
		skipWS()
		if i < len(b) && b[i] == ',' {
			i++
		}
	}
}

// jsonString decodes the string literal at the start of b.
func jsonString(b []byte) (string, int, bool) {
	var sb []byte
	for i := 1; i < len(b); i++ {
		switch c := b[i]; c {
		case '"':
			if sb == nil {
				return string(b[1:i]), i + 1, true
			}
			return string(sb), i + 1, true
		case '\\':
			if sb == nil {
				sb = append([]byte{}, b[1:i]...)
			}
			if i+1 >= len(b) {
				return "", 0, false
			}
			i++
			switch b[i] {
			case 'n':
				sb = append(sb, '\n')
			case 't':
				sb = append(sb, '\t')
			case 'r':
				sb = append(sb, '\r')
			case 'u':
				if i+4 < len(b) {
					if r, err := strconv.ParseUint(string(b[i+1:i+5]), 16, 32); err == nil {
						sb = append(sb, string(rune(r))...)
						i += 4
						continue
					}
				}
				sb = append(sb, 'u')
			default:
				sb = append(sb, b[i]) // \" \\ \/
			}
		default:
			if sb != nil {
				sb = append(sb, c)
			}
		}
	}
	return "", 0, false
}

// skipNested returns the length of the object/array at the start of b.
func skipNested(b []byte) (int, bool) {
	depth := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			_, n, ok := jsonString(b[i:])
			if !ok {
				return 0, false
			}
			i += n - 1
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}

// ---- plain text ----

// guessLevel looks for a level word near the start of a line.
func guessLevel(line []byte) string {
	head := line
	if len(head) > 120 {
		head = head[:120]
	}
	upper := bytes.ToUpper(head)
	words := []struct {
		w     string
		level string
	}{
		{"FATAL", "error"}, {"PANIC", "error"}, {"CRITICAL", "error"}, {"CRIT", "error"},
		{"ERROR", "error"}, {"ERR", "error"}, {"EMERG", "error"}, {"ALERT", "error"},
		{"WARNING", "warn"}, {"WARN", "warn"},
		{"NOTICE", "info"}, {"INFO", "info"},
		{"DEBUG", "debug"}, {"TRACE", "debug"},
	}
	for _, w := range words {
		if i := bytes.Index(upper, []byte(w.w)); i >= 0 {
			// Whole word only: "ERROR" yes, "TERRORIST" no.
			before := i == 0 || !isWordByte(upper[i-1])
			after := i+len(w.w) == len(upper) || !isWordByte(upper[i+len(w.w)])
			if before && after {
				return w.level
			}
		}
	}
	return ""
}

func isWordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}
