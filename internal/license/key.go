// Package license handles self-hosted licence keys.
//
// A licence key is a short text that says how many hosts a self-hosted
// Ulmetry server may monitor and until when. It is signed with Ed25519:
// app.aivapour.com holds the private key and signs; every ulm-server binary
// holds the public key and checks signatures offline, so a key works
// without an internet connection and can't be edited (changing one
// character breaks the signature).
//
// Format: "ULM1." + base64url(payload JSON) + "." + base64url(signature),
// where the signature covers the "ULM1.<payload>" part.
package license

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// prefix starts every key; the number is the format version.
const prefix = "ULM1."

// Kinds of licence.
const (
	KindFree    = "free"    // free hosts, renewed by the daily check-in while free keys are on
	KindMonthly = "monthly" // paid per host, billed monthly through Stripe
	KindYearly  = "yearly"  // paid per host, billed yearly through Stripe
	KindManual  = "manual"  // issued by hand by the super-admin
)

// Payload is what a key says. Short JSON names keep keys short.
type Payload struct {
	ID       int64  `json:"lid"` // licence ID on app.aivapour.com
	Customer string `json:"sub"` // organisation or company name
	Email    string `json:"em"`  // owner's email
	Hosts    int    `json:"h"`   // hosts allowed on one server
	Kind     string `json:"k"`   // KindFree, KindMonthly, …
	IssuedAt int64  `json:"iat"` // unix seconds
	Expires  int64  `json:"exp"` // unix seconds
	Audience string `json:"aud"` // always "ulmetry"
}

// ExpiresAt returns the expiry as a time.
func (p Payload) ExpiresAt() time.Time { return time.Unix(p.Expires, 0) }

// Errors from Parse.
var (
	ErrMalformed = errors.New("this is not an Ulmetry licence key")
	ErrSignature = errors.New("the licence key's signature is not valid (was it changed, or made for another build?)")
)

// Sign makes a key for p with the private key.
func Sign(p Payload, priv ed25519.PrivateKey) (string, error) {
	p.Audience = "ulmetry"
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	signed := prefix + base64.RawURLEncoding.EncodeToString(raw)
	sig := ed25519.Sign(priv, []byte(signed))
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// Parse checks a key's signature with pub and returns what it says. It
// does not check the expiry: an expired key is still a real key (the
// server then gives a grace period), so callers compare Expires themselves.
func Parse(key string, pub ed25519.PublicKey) (Payload, error) {
	var p Payload
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, prefix) || len(key) > 2048 {
		return p, ErrMalformed
	}
	dot := strings.LastIndexByte(key, '.')
	if dot <= len(prefix) {
		return p, ErrMalformed
	}
	signed, sigText := key[:dot], key[dot+1:]
	sig, err := base64.RawURLEncoding.DecodeString(sigText)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return p, ErrMalformed
	}
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, []byte(signed), sig) {
		return p, ErrSignature
	}
	raw, err := base64.RawURLEncoding.DecodeString(signed[len(prefix):])
	if err != nil {
		return p, ErrMalformed
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&p); err != nil || p.Audience != "ulmetry" {
		return p, ErrMalformed
	}
	if p.Hosts < 0 || p.Expires <= 0 {
		return p, fmt.Errorf("%w: bad host count or expiry", ErrMalformed)
	}
	return p, nil
}

// ParseSeed decodes a private key given as base64 (the 32-byte seed, as
// printed by `ulm-server license keygen`).
func ParseSeed(s string) (ed25519.PrivateKey, error) {
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the signing key must be the base64 seed printed by `ulm-server license keygen`")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// ParsePublic decodes a base64 public key.
func ParsePublic(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("not a base64 Ed25519 public key")
	}
	return ed25519.PublicKey(b), nil
}
