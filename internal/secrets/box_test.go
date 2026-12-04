package secrets

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSealOpen(t *testing.T) {
	b, err := New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	s1 := b.Seal([]byte("bot-token-123"))
	s2 := b.Seal([]byte("bot-token-123"))
	if bytes.Equal(s1, s2) {
		t.Error("same plaintext sealed twice gave identical output (nonce reuse)")
	}
	got, err := b.Open(s1)
	if err != nil || string(got) != "bot-token-123" {
		t.Fatalf("Open = %q, %v", got, err)
	}
	s1[len(s1)-1] ^= 1
	if _, err := b.Open(s1); err != ErrDecrypt {
		t.Errorf("tampered value: %v", err)
	}
	other, _ := New(bytes.Repeat([]byte{8}, 32))
	if _, err := other.Open(s2); err != ErrDecrypt {
		t.Errorf("wrong key: %v", err)
	}
}

func TestLoadCreatesAndReusesKeyFile(t *testing.T) {
	t.Setenv("ULM_SECRET_KEY", "")
	dir := t.TempDir()
	b1, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	sealed := b1.Seal([]byte("x"))
	b2, err := Load(dir) // second start: same key from the file
	if err != nil {
		t.Fatal(err)
	}
	if got, err := b2.Open(sealed); err != nil || string(got) != "x" {
		t.Fatalf("reloaded key can't open: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(filepath.Join(dir, "secret.key"))
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("key file mode %v, want 0600", fi.Mode().Perm())
		}
	}
}

func TestLoadFromEnv(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	t.Setenv("ULM_SECRET_KEY", base64.StdEncoding.EncodeToString(key))
	dir := t.TempDir()
	if _, err := Load(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "secret.key")); !os.IsNotExist(err) {
		t.Error("key file created although the env var is set")
	}
	t.Setenv("ULM_SECRET_KEY", "not base64!")
	if _, err := Load(dir); err == nil {
		t.Error("bad env key accepted")
	}
}
