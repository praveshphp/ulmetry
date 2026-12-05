package totp

import (
	"encoding/base32"
	"strings"
	"testing"
	"time"
)

// The RFC 6238 test vectors use the ASCII secret "12345678901234567890"
// and 8 digits; the last 6 digits are the 6-digit code.
func TestRFC6238Vectors(t *testing.T) {
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte("12345678901234567890"))
	cases := map[int64]string{
		59:          "287082", // 94287082
		1111111109:  "081804", // 07081804
		1111111111:  "050471", // 14050471
		1234567890:  "005924", // 89005924
		2000000000:  "279037", // 69279037
		20000000000: "353130", // 65353130
	}
	for ts, want := range cases {
		got, err := Code(secret, Counter(time.Unix(ts, 0)))
		if err != nil || got != want {
			t.Errorf("t=%d: got %s, want %s (%v)", ts, got, want, err)
		}
	}
}

func TestVerifyWindow(t *testing.T) {
	secret, _ := NewSecret()
	now := time.Unix(1_800_000_000, 0)
	prev, _ := Code(secret, Counter(now)-1)
	if _, ok := Verify(secret, prev, now); !ok {
		t.Error("previous step rejected")
	}
	old, _ := Code(secret, Counter(now)-3)
	if _, ok := Verify(secret, old, now); ok {
		t.Error("code from 90 s ago accepted")
	}
	cur, _ := Code(secret, Counter(now))
	if n, ok := Verify(secret, cur[:3]+" "+cur[3:], now); !ok || n != Counter(now) {
		t.Error("code with a space rejected")
	}
	if _, ok := Verify(secret, "12345", now); ok {
		t.Error("5 digits accepted")
	}
}

func TestURL(t *testing.T) {
	u := URL("Ulmetry", "a@example.com", "ABC")
	if !strings.HasPrefix(u, "otpauth://totp/Ulmetry:a@example.com?") || !strings.Contains(u, "secret=ABC") {
		t.Errorf("URL = %s", u)
	}
}
