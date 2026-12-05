package scrub

import (
	"strings"
	"testing"
)

func TestString(t *testing.T) {
	cases := []struct {
		flags    int
		in, want string
	}{
		// Emails
		{Emails, "user john.doe+x@example.co.uk logged in", "user [email] logged in"},
		{Emails, "mail to a@b.io.", "mail to [email]."},
		{Emails, "@mention and foo@bar and x@y.1", "@mention and foo@bar and x@y.1"},
		{Emails, `{"email":"Ann@Example.com"}`, `{"email":"[email]"}`},

		// IPs
		{IPs, "client 203.0.113.7 GET /", "client [ip] GET /"},
		{IPs, "addr:10.0.0.1:8080 up", "addr:[ip]:8080 up"},
		{IPs, "version 1.2.3.4.5 and 999.1.1.1 and 1.2.3", "version 1.2.3.4.5 and 999.1.1.1 and 1.2.3"},
		{IPs, "from 2001:db8::1 and ::1 and fe80::1ff:fe23:4567:890a", "from [ip] and [ip] and [ip]"},
		{IPs, "full 2001:0db8:85a3:0000:0000:8a2e:0370:7334 ok", "full [ip] ok"},
		{IPs, "at 12:30:45 Foo::bar Feed::add aa:bb:cc:dd:ee:ff", "at 12:30:45 Foo::bar Feed::add aa:bb:cc:dd:ee:ff"},
		{IPs, "2024-12-05T10:20:30Z", "2024-12-05T10:20:30Z"},

		// Tokens
		{Tokens, "Authorization: Bearer abcDEF123456789xyz", "Authorization: Bearer [token]"},
		{Tokens, "Basic dXNlcjpwYXNzd29yZA==", "Basic [token]"},
		{Tokens, "jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sflKxwRJSMeKKF2QT4fwpM done", "jwt [token] done"},
		{Tokens, "key sk_live_51HxYzAbCdEfGhIjKlMn used", "key [token] used"},
		{Tokens, "ingest ulm_0123456789abcdefABCDEF ok", "ingest [token] ok"},
		{Tokens, "GET /login?user=bob&password=hunter2&x=1", "GET /login?user=bob&password=[token]&x=1"},
		{Tokens, `{"api_key": "abc123", "name": "x"}`, `{"api_key": "[token]", "name": "x"}`},
		{Tokens, "DB_PASSWORD=s3cr3t next", "DB_PASSWORD=[token] next"},
		{Tokens, "sha256 " + strings.Repeat("ab", 32) + " end", "sha256 [token] end"},
		// Trace IDs (32 hex) stay.
		{Tokens, "trace 4bf92f3577b34da6a3ce929d0e0e4736", "trace 4bf92f3577b34da6a3ce929d0e0e4736"},
		{Tokens, "short sk_live_abc and tokens: none", "short sk_live_abc and tokens: none"},

		// Cards
		{Cards, "paid with 4111 1111 1111 1111 today", "paid with [card] today"},
		{Cards, "card=4111-1111-1111-1111", "card=[card]"},
		{Cards, "amex 378282246310005.", "amex [card]."},
		{Cards, "not luhn 4111111111111112", "not luhn 4111111111111112"},
		{Cards, "ts 1733400000000 ns 1733400000000000000", "ts 1733400000000 ns 1733400000000000000"},
		{Cards, "list 200 300 400 500 600", "list 200 300 400 500 600"},

		// Combined; overlapping matches don't corrupt the output.
		{All, "u=a@b.com ip=1.2.3.4 password=x card 5555555555554444", "u=[email] ip=[ip] password=[token] card [card]"},
		{0, "a@b.com", "a@b.com"},
		{All, "", ""},
		{All, "plain text with nothing to hide", "plain text with nothing to hide"},
	}
	for _, c := range cases {
		if got := String(c.in, c.flags); got != c.want {
			t.Errorf("String(%q, %d)\n got %q\nwant %q", c.in, c.flags, got, c.want)
		}
	}
}

// Nothing to scrub: the input comes back without allocating.
func TestNoAllocWhenClean(t *testing.T) {
	s := "GET /api/v1/users/42 200 12ms user-agent=curl/8.0 host=web-1"
	allocs := testing.AllocsPerRun(100, func() { _ = String(s, All) })
	if allocs != 0 {
		t.Fatalf("allocs = %v, want 0", allocs)
	}
}

func FuzzString(f *testing.F) {
	f.Add("a@b.com 1.2.3.4 ::1 Bearer xxxxxxxxxxxx 4111111111111111 password=1")
	f.Fuzz(func(t *testing.T, s string) {
		_ = String(s, All) // must not panic
	})
}

var sink string

func BenchmarkClean(b *testing.B) {
	s := `127.0.0.1 - - [05/Dec/2026:10:20:30 +0000] "GET /api/v1/products/42?page=2 HTTP/1.1" 200 5123 "-" "Mozilla/5.0"`
	s = strings.Replace(s, "127.0.0.1", "web", 1) // a line with nothing to scrub
	b.SetBytes(int64(len(s)))
	for b.Loop() {
		sink = String(s, All)
	}
}

func BenchmarkDirty(b *testing.B) {
	s := `203.0.113.9 - - [05/Dec/2026:10:20:30 +0000] "POST /login?email=ann@example.com&token=abc123 HTTP/1.1" 302 0 "-" "Mozilla/5.0"`
	b.SetBytes(int64(len(s)))
	for b.Loop() {
		sink = String(s, All)
	}
}

func BenchmarkKinds(b *testing.B) {
	s := `web - - [05/Dec/2026:10:20:30 +0000] "GET /api/v1/products/42?page=2 HTTP/1.1" 200 5123 "-" "Mozilla/5.0"`
	for _, k := range []struct {
		name string
		f    int
	}{{"emails", Emails}, {"ips", IPs}, {"tokens", Tokens}, {"cards", Cards}} {
		b.Run(k.name, func(b *testing.B) {
			for b.Loop() {
				sink = String(s, k.f)
			}
		})
	}
}
