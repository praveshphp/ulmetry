package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	otlpv1 "github.com/praveshphp/ulmetry/proto/ulmetry/otlp"
)

var quiet = slog.New(slog.DiscardHandler)

// writeCert creates a self-signed certificate for 127.0.0.1 / localhost.
func writeCert(t *testing.T, dir, name string, serial int64) (certFile, keyFile string, pool *x509.CertPool) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	certFile, keyFile = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)
	c, _ := x509.ParseCertificate(der)
	pool = x509.NewCertPool()
	pool.AddCert(c)
	return certFile, keyFile, pool
}

func TestSetupTLSErrors(t *testing.T) {
	cert, key, _ := writeCert(t, t.TempDir(), "a", 1)
	for name, o := range map[string]TLSOptions{
		"both modes":   {Domains: []string{"a.example.com"}, CertFile: cert, KeyFile: key},
		"cert, no key": {CertFile: cert},
		"missing file": {CertFile: "nope.crt", KeyFile: "nope.key"},
	} {
		if _, _, err := setupTLS(o, t.TempDir(), ":443", quiet); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, h, err := setupTLS(TLSOptions{Domains: []string{"a.example.com"}}, t.TempDir(), ":443", quiet); err != nil || h == nil {
		t.Errorf("autocert setup: %v", err)
	}
}

func TestRedirectToHTTPS(t *testing.T) {
	for addr, want := range map[string]string{":443": "https://example.com/x?y=1", ":8443": "https://example.com:8443/x?y=1"} {
		w := httptest.NewRecorder()
		redirectToHTTPS(addr).ServeHTTP(w, httptest.NewRequest("GET", "http://example.com:80/x?y=1", nil))
		if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != want {
			t.Errorf("%s: %d → %s, want %s", addr, w.Code, w.Header().Get("Location"), want)
		}
	}
}

func TestCertReloader(t *testing.T) {
	dir := t.TempDir()
	cert, key, _ := writeCert(t, dir, "c", 1)
	r := &certReloader{certFile: cert, keyFile: key}
	first, err := r.load()
	if err != nil {
		t.Fatal(err)
	}
	// A renewed certificate (new serial) replaces the files.
	writeCert(t, dir, "c", 2)
	os.Chtimes(cert, time.Now().Add(time.Minute), time.Now().Add(time.Minute))
	r.checked = time.Time{} // skip the 30 s wait
	got, _ := r.get(nil)
	if got == first {
		t.Error("renewed certificate not picked up")
	}
}

func freeAddr(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// TestServeTLS runs the whole server with a certificate file and checks
// HTTPS (HTTP/2), the HSTS header, the plain-HTTP redirect and gRPC (OTLP)
// over TLS on the main port.
func TestServeTLS(t *testing.T) {
	dir := t.TempDir()
	cert, key, pool := writeCert(t, dir, "srv", 1)
	listen, plain := freeAddr(t), freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{DataDir: filepath.Join(dir, "data"), Listen: listen, Log: quiet,
			TLS: TLSOptions{CertFile: cert, KeyFile: key, HTTPListen: plain}})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}()

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, ForceAttemptHTTP2: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var resp *http.Response
	var err error
	for i := 0; i < 100; i++ { // wait for the server to start
		if resp, err = client.Get("https://" + listen + "/api/v1/health"); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.ProtoMajor != 2 || resp.Header.Get("Strict-Transport-Security") == "" {
		t.Errorf("https health: %d, HTTP/%d, HSTS %q", resp.StatusCode, resp.ProtoMajor, resp.Header.Get("Strict-Transport-Security"))
	}

	resp, err = client.Get("http://" + plain + "/apm?range=1h")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_, port, _ := net.SplitHostPort(listen)
	if want := "https://127.0.0.1:" + port + "/apm?range=1h"; resp.StatusCode != 301 || resp.Header.Get("Location") != want {
		t.Errorf("redirect: %d %s, want %s", resp.StatusCode, resp.Header.Get("Location"), want)
	}

	// gRPC over TLS on the main port reaches the OTLP service (and is
	// refused for lack of a key, which proves it got there).
	conn, err := grpc.NewClient(listen, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: pool})))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = conn.Invoke(context.Background(), "/opentelemetry.proto.collector.trace.v1.TraceService/Export", &otlpv1.ExportTraceServiceRequest{}, &otlpv1.ExportTraceServiceResponse{})
	if err == nil || !strings.Contains(err.Error(), "ingest key") {
		t.Errorf("grpc over tls: %v (want an ingest-key error)", err)
	}
}
