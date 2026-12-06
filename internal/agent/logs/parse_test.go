package logs

import (
	"testing"
	"time"
)

func field(p parsed, name string) string {
	for _, f := range p.fields {
		if f.Name == name {
			return f.Value
		}
	}
	return ""
}

func TestParseAccess(t *testing.T) {
	cases := []struct {
		line                       string
		status, path, level, durMs string
	}{
		{`203.0.113.9 - - [04/Dec/2026:10:00:00 +0000] "GET /shop?id=1 HTTP/1.1" 200 5123 "https://example.com/" "Mozilla/5.0 (X11)" 0.123`,
			"200", "/shop?id=1", "info", "123.0"},
		{`10.0.0.1 - bob [04/Dec/2026:10:00:01 +0100] "POST /checkout HTTP/2.0" 502 0 "-" "curl/8.0" rt=1.500`,
			"502", "/checkout", "error", "1500.0"},
		// OpenLiteSpeed default (no request time).
		{`192.168.1.5 - - [04/Dec/2026:10:00:02 +0000] "GET /wp-login.php HTTP/1.1" 404 1234 "-" "Mozilla/5.0"`,
			"404", "/wp-login.php", "warn", ""},
		// Apache (or LiteSpeed) combined + %D: microseconds.
		{`198.51.100.7 - - [04/Dec/2026:10:00:03 +0000] "GET /blog/hello HTTP/1.1" 200 812 "-" "Mozilla/5.0" 183245`,
			"200", "/blog/hello", "info", "183.2"},
		// Labelled units.
		{`198.51.100.7 - - [04/Dec/2026:10:00:03 +0000] "GET /a HTTP/1.1" 200 1 "-" "x" us=2500`, "200", "/a", "info", "2.5"},
		{`198.51.100.7 - - [04/Dec/2026:10:00:03 +0000] "GET /a HTTP/1.1" 200 1 "-" "x" ms=42`, "200", "/a", "info", "42.0"},
		// Apache common format with %D after the byte count.
		{`198.51.100.8 - - [04/Dec/2026:10:00:04 +0000] "POST /api HTTP/1.1" 201 77 5000`, "201", "/api", "info", "5.0"},
		// Two whole numbers (e.g. request length and port): ambiguous, no time.
		{`198.51.100.9 - - [04/Dec/2026:10:00:05 +0000] "GET /b HTTP/1.1" 200 5 "-" "x" 512 443`, "200", "/b", "info", ""},
	}
	for _, c := range cases {
		p, ok := parseAccess([]byte(c.line))
		if !ok {
			t.Fatalf("not parsed: %s", c.line)
		}
		if field(p, "status") != c.status || field(p, "path") != c.path || p.level != c.level || field(p, "duration_ms") != c.durMs {
			t.Errorf("%s\n got status=%s path=%s level=%s dur=%s", c.line, field(p, "status"), field(p, "path"), p.level, field(p, "duration_ms"))
		}
	}
	p, _ := parseAccess([]byte(cases[1].line))
	if want := time.Date(2026, 12, 4, 9, 0, 1, 0, time.UTC); !p.ts.Equal(want) {
		t.Errorf("ts = %v, want %v", p.ts, want)
	}
	if field(p, "user_agent") != "curl/8.0" || field(p, "client_ip") != "10.0.0.1" || field(p, "referer") != "" {
		t.Errorf("fields = %v", p.fields)
	}
	if _, ok := parseAccess([]byte("just some text")); ok {
		t.Error("plain text parsed as access log")
	}
	// Apache vhost_combined: the virtual host comes first.
	p, ok := parseAccess([]byte(`shop.example.com:443 203.0.113.20 - - [04/Dec/2026:10:00:06 +0000] "GET /cart HTTP/2.0" 200 900 "-" "Mozilla/5.0" 7300`))
	if !ok || field(p, "client_ip") != "203.0.113.20" || field(p, "vhost") != "shop.example.com" || field(p, "duration_ms") != "7.3" {
		t.Errorf("vhost_combined: ok=%v fields=%v", ok, p.fields)
	}
}

func TestParsePHP(t *testing.T) {
	line := `[04-Dec-2026 10:00:00 UTC] PHP Fatal error:  Uncaught Error: Call to undefined function foo() in /var/www/html/index.php on line 12`
	p, ok := parsePHP([]byte(line))
	if !ok || p.level != "error" || field(p, "php_level") != "Fatal error" ||
		field(p, "file") != "/var/www/html/index.php" || field(p, "line") != "12" {
		t.Fatalf("got %+v ok=%v", p, ok)
	}
	if !p.ts.Equal(time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("ts = %v", p.ts)
	}
	w, _ := parsePHP([]byte(`[04-Dec-2026 10:00:00 Europe/Berlin] PHP Warning:  Undefined variable $x in /a.php on line 3`))
	if w.level != "warn" || !w.ts.Equal(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("warning: level=%s ts=%v", w.level, w.ts)
	}
	if startsEntry(ParserPHP, []byte("#0 /var/www/x.php(3): foo()")) {
		t.Error("stack trace line treated as a new entry")
	}
	if !startsEntry(ParserPHP, []byte(line)) {
		t.Error("PHP line not treated as a new entry")
	}
}

func TestParseJSON(t *testing.T) {
	line := `{"time":"2026-12-04T10:00:00.5Z","level":"ERROR","msg":"payment failed\n\"card\"","order_id":1234,"ok":false,"ctx":{"a":[1,2,{"b":"}"}]},"user":"ünï"}`
	p, ok := parseJSON([]byte(line))
	if !ok {
		t.Fatal("not parsed")
	}
	if p.msg != "payment failed\n\"card\"" || p.level != "error" || field(p, "order_id") != "1234" ||
		field(p, "ok") != "false" || field(p, "user") != "ünï" || field(p, "ctx") != "" {
		t.Errorf("got %+v", p)
	}
	if !p.ts.Equal(time.Date(2026, 12, 4, 10, 0, 0, 5e8, time.UTC)) {
		t.Errorf("ts = %v", p.ts)
	}
	for _, bad := range []string{`{"a":`, `{"a" 1}`, `not json`, `{"a":"unterminated}`} {
		if _, ok := parseJSON([]byte(bad)); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	unix, _ := parseJSON([]byte(`{"ts":1733306400123,"message":"x"}`))
	if unix.ts.UnixMilli() != 1733306400123 {
		t.Errorf("unix ms ts = %v", unix.ts)
	}
}

func TestGuessLevelAndAuto(t *testing.T) {
	cases := map[string]string{
		"2026-12-04 10:00:00 ERROR connection refused": "error",
		"[warn] disk almost full":                      "warn",
		"INFO: started":                                "info",
		"the terrorist alert movie":                    "error", // "alert" is a level word
		"nothing to see here":                          "",
	}
	for line, want := range cases {
		if got := guessLevel([]byte(line)); got != want {
			t.Errorf("guessLevel(%q) = %q, want %q", line, got, want)
		}
	}
	// auto picks the right parser per line.
	if p := parseLine(ParserAuto, []byte(`{"level":"warn","msg":"x"}`)); p.level != "warn" {
		t.Errorf("auto json: %+v", p)
	}
	if p := parseLine(ParserAuto, []byte(`1.2.3.4 - - [04/Dec/2026:10:00:00 +0000] "GET / HTTP/1.1" 503 1 "-" "x"`)); p.level != "error" || field(p, "status") != "503" {
		t.Errorf("auto access: %+v", p)
	}
}

func BenchmarkParseAccess(b *testing.B) {
	line := []byte(`203.0.113.9 - - [04/Dec/2026:10:00:00 +0000] "GET /shop?id=1 HTTP/1.1" 200 5123 "https://example.com/" "Mozilla/5.0 (X11)" 0.123`)
	b.ReportAllocs()
	for b.Loop() {
		parseAccess(line)
	}
}

func BenchmarkParseJSON(b *testing.B) {
	line := []byte(`{"time":"2026-12-04T10:00:00Z","level":"info","msg":"request done","path":"/api/x","status":200,"duration_ms":12.5}`)
	b.ReportAllocs()
	for b.Loop() {
		parseJSON(line)
	}
}
