package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/praveshphp/ulmetry/internal/license"
)

// cmdLicenseKeygen makes the licence signing key pair, once. The private
// key goes to a file (mode 0600) and must be kept secret: whoever has it
// can make licence keys. The public key goes into deploy/license.pub,
// which `make release` builds into the binaries.
func cmdLicenseKeygen(args []string) error {
	fs := flag.NewFlagSet("license keygen", flag.ExitOnError)
	out := fs.String("out", "license-signing.key", "file to write the private key to (must not exist)")
	pubOut := fs.String("pub", "deploy/license.pub", "file to write the public key to")
	fs.Parse(args)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	seed := base64.StdEncoding.EncodeToString(priv.Seed())
	// O_EXCL: never overwrite an existing private key by accident.
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("write private key: %w", err)
	}
	if _, err := fmt.Fprintln(f, seed); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	pubText := base64.StdEncoding.EncodeToString(pub)
	if err := os.WriteFile(*pubOut, []byte(pubText+"\n"), 0o644); err != nil {
		return fmt.Errorf("write public key: %w", err)
	}
	fmt.Printf("Private key written to %s. Keep it secret and backed up, and do not commit it.\n", *out)
	fmt.Printf("Set its content as ULM_LICENSE_SIGNING_KEY on app.aivapour.com only.\n")
	fmt.Printf("Public key written to %s (commit this one; make release builds it in):\n%s\n", *pubOut, pubText)
	return nil
}

// cmdLicenseCreate signs a key offline, without a licence server: for
// your own servers, or a customer who never connects to the internet. Such
// a key isn't listed on app.aivapour.com (its check-ins say "unknown").
// Keys for customers are better issued under Admin → Self-hosted.
func cmdLicenseCreate(args []string) error {
	fs := flag.NewFlagSet("license create", flag.ExitOnError)
	hosts := fs.Int("hosts", 1, "hosts the key allows")
	expires := fs.String("expires", "", "last valid day, YYYY-MM-DD (required)")
	customer := fs.String("customer", "", "customer name (required)")
	email := fs.String("email", "", "customer email")
	fs.Parse(args)
	signing := os.Getenv("ULM_LICENSE_SIGNING_KEY")
	if signing == "" {
		return errors.New("set ULM_LICENSE_SIGNING_KEY to the private key from `ulm-server license keygen`")
	}
	priv, err := license.ParseSeed(signing)
	if err != nil {
		return err
	}
	if !license.Matches(priv) {
		return errors.New("ULM_LICENSE_SIGNING_KEY does not match the public key built into this binary")
	}
	day, err := time.Parse("2006-01-02", *expires)
	if err != nil || *customer == "" || *hosts < 1 {
		return errors.New("-customer, -expires YYYY-MM-DD and -hosts ≥ 1 are required")
	}
	key, err := license.Sign(license.Payload{Customer: *customer, Email: *email, Hosts: *hosts, Kind: license.KindManual,
		IssuedAt: time.Now().Unix(), Expires: day.Add(24*time.Hour - time.Second).Unix()}, priv)
	if err != nil {
		return err
	}
	fmt.Println(key)
	return nil
}
