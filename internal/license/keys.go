package license

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
)

// releasePublicKey is the production public key (base64), set at link time
// by `make release` from deploy/license.pub:
//
//	-ldflags "-X github.com/praveshphp/ulmetry/internal/license.releasePublicKey=..."
//
// Builds without it (make build, go run, tests) use the development key
// below, so keys signed for development never work on a release binary.
var releasePublicKey = ""

// The development key pair is derived from a fixed text, so anyone with
// the source can sign development keys. That is fine: release binaries
// don't accept them.
var devPrivate = ed25519.NewKeyFromSeed(devSeed())

func devSeed() []byte {
	s := sha256.Sum256([]byte("ulmetry development licence key, not for production"))
	return s[:]
}

// DevSigningKey is the development private key as base64, for
// ULM_LICENSE_SIGNING_KEY on development and test servers.
func DevSigningKey() string { return base64.StdEncoding.EncodeToString(devSeed()) }

// PublicKey returns the public key this binary trusts.
func PublicKey() ed25519.PublicKey {
	if releasePublicKey != "" {
		if pub, err := ParsePublic(releasePublicKey); err == nil {
			return pub
		}
		// A broken release key must not fall back to the development key.
		return ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	}
	return devPrivate.Public().(ed25519.PublicKey)
}

// IsRelease reports whether this binary carries the production key.
func IsRelease() bool { return releasePublicKey != "" }

// Matches reports whether priv is the private half of the trusted public
// key (SaaS mode refuses to start otherwise; see server).
func Matches(priv ed25519.PrivateKey) bool {
	pub, ok := priv.Public().(ed25519.PublicKey)
	return ok && pub.Equal(PublicKey())
}
