package license

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"
)

func devKey(t testing.TB) ed25519.PrivateKey {
	t.Helper()
	priv, err := ParseSeed(DevSigningKey())
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

func TestSignAndParse(t *testing.T) {
	priv := devKey(t)
	if !Matches(priv) || IsRelease() {
		t.Fatal("test builds should trust the development key")
	}
	want := Payload{ID: 7, Customer: "Acme Ltd", Email: "ops@acme.test", Hosts: 5, Kind: KindMonthly,
		IssuedAt: 1_800_000_000, Expires: 1_802_600_000}
	key, err := Sign(want, priv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, "ULM1.") || len(key) > 400 {
		t.Fatalf("unexpected key shape (%d chars): %s", len(key), key)
	}
	got, err := Parse("  "+key+"\n", PublicKey()) // pasted with spaces
	if err != nil {
		t.Fatal(err)
	}
	want.Audience = "ulmetry"
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if !got.ExpiresAt().Equal(time.Unix(1_802_600_000, 0)) {
		t.Fatal("ExpiresAt")
	}
	// Ed25519 is deterministic: the same payload gives the same key, so
	// keys can be re-made from the database at any time.
	again, _ := Sign(want, priv)
	if again != key {
		t.Fatal("signing is not deterministic")
	}
}

func TestTamperedAndForeignKeys(t *testing.T) {
	priv := devKey(t)
	key, _ := Sign(Payload{ID: 1, Hosts: 1, Kind: KindFree, Expires: 2_000_000_000}, priv)

	// Change the payload (more hosts) and keep the old signature.
	parts := strings.Split(key, ".")
	forged, _ := Sign(Payload{ID: 1, Hosts: 999, Kind: KindFree, Expires: 2_000_000_000}, priv)
	fparts := strings.Split(forged, ".")
	if _, err := Parse(parts[0]+"."+fparts[1]+"."+parts[2], PublicKey()); !errors.Is(err, ErrSignature) {
		t.Fatalf("edited payload: %v", err)
	}
	// Signed by someone else.
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	foreign, _ := Sign(Payload{ID: 1, Hosts: 999, Kind: KindFree, Expires: 2_000_000_000}, other)
	if _, err := Parse(foreign, PublicKey()); !errors.Is(err, ErrSignature) {
		t.Fatalf("foreign key: %v", err)
	}
	for _, bad := range []string{"", "hello", "ULM1.", "ULM1.abc", "ULM1.abc.def", "ULM2." + parts[1] + "." + parts[2], strings.Repeat("x", 5000)} {
		if _, err := Parse(bad, PublicKey()); err == nil {
			t.Errorf("%q: accepted", bad)
		}
	}
}

func TestSeedAndPublicParsing(t *testing.T) {
	if _, err := ParseSeed("not base64!"); err == nil {
		t.Error("bad seed accepted")
	}
	if _, err := ParsePublic("AAAA"); err == nil {
		t.Error("short public key accepted")
	}
	// A broken release key must not fall back to trusting the dev key.
	old := releasePublicKey
	releasePublicKey = "broken"
	defer func() { releasePublicKey = old }()
	if Matches(devKey(t)) {
		t.Fatal("broken release key trusted the development key")
	}
}

func FuzzParse(f *testing.F) {
	key, _ := Sign(Payload{ID: 1, Hosts: 1, Kind: KindFree, Expires: 2_000_000_000}, devKey(f))
	f.Add(key)
	f.Add("ULM1.e30.AAAA")
	f.Fuzz(func(t *testing.T, s string) {
		Parse(s, PublicKey()) // must never panic
	})
}
