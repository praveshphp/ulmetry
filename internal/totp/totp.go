// Package totp implements time-based one-time passwords (RFC 6238), the
// 6-digit codes of authenticator apps (Google Authenticator, 1Password,
// Authy…), using only the standard library.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Step is how long one code is valid; every app uses 30 s.
const Step = 30 * time.Second

// b32 is base32 without "=" padding, the format apps expect.
var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret returns a random 160-bit secret, base32-encoded.
func NewSecret() (string, error) {
	var raw [20]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return b32.EncodeToString(raw[:]), nil
}

// URL is the otpauth:// link an app reads from the QR code.
func URL(issuer, account, secret string) string {
	v := url.Values{}
	v.Set("secret", secret)
	v.Set("issuer", issuer)
	v.Set("algorithm", "SHA1")
	v.Set("digits", "6")
	v.Set("period", "30")
	label := url.PathEscape(issuer + ":" + account)
	return "otpauth://totp/" + label + "?" + v.Encode()
}

// Code returns the code for the 30-second step counter.
func Code(secret string, counter uint64) (string, error) {
	key, err := b32.DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil {
		return "", fmt.Errorf("bad secret: %w", err)
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	// "Dynamic truncation" from RFC 4226: the low 4 bits of the last byte
	// pick where to read 31 bits from.
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1_000_000), nil
}

// Counter is the step number for t.
func Counter(t time.Time) uint64 { return uint64(t.Unix()) / uint64(Step/time.Second) }

// Verify checks code against the steps just before, at and after now (one
// step either way, for clock drift and typing time). It returns the
// matching counter so callers can refuse a code that was already used.
func Verify(secret, code string, now time.Time) (uint64, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != 6 {
		return 0, false
	}
	c := Counter(now)
	for _, n := range []uint64{c, c - 1, c + 1} {
		want, err := Code(secret, n)
		if err != nil {
			return 0, false
		}
		// Constant-time compare: no timing hint about which digits match.
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return n, true
		}
	}
	return 0, false
}
