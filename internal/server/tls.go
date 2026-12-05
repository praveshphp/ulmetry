package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

// TLSOptions turn on HTTPS. Either Domains (automatic Let's Encrypt
// certificates) or CertFile/KeyFile (your own certificate) are set.
type TLSOptions struct {
	Domains    []string // e.g. app.example.com, ingest.example.com
	Email      string   // optional contact for Let's Encrypt expiry notices
	CacheDir   string   // where certificates are kept (default <data>/certs)
	CertFile   string
	KeyFile    string
	HTTPListen string // plain-HTTP port for ACME challenges and redirects (":80"; "" = off)
	// Allow, if set, lets automatic certificates be issued for more names than
	// Domains (verified customer status domains).
	Allow func(host string) bool
}

// Enabled reports whether HTTPS is configured.
func (o TLSOptions) Enabled() bool { return len(o.Domains) > 0 || o.CertFile != "" }

// setupTLS returns the TLS config for the HTTPS listeners and the handler
// for the plain-HTTP port (ACME challenges, then a redirect to HTTPS).
func setupTLS(o TLSOptions, dataDir, httpsAddr string, log *slog.Logger) (*tls.Config, http.Handler, error) {
	redirect := redirectToHTTPS(httpsAddr)
	switch {
	case len(o.Domains) > 0 && o.CertFile != "":
		return nil, nil, errors.New("use either -tls-domains or -tls-cert/-tls-key, not both")
	case len(o.Domains) > 0:
		cache := o.CacheDir
		if cache == "" {
			cache = filepath.Join(dataDir, "certs")
		}
		m := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: hostPolicy(o), // never request certs for other names
			Cache:      autocert.DirCache(cache),
			Email:      o.Email,
		}
		cfg := m.TLSConfig() // includes "h2" and the tls-alpn-01 challenge protocol
		cfg.MinVersion = tls.VersionTLS12
		log.Info("tls: automatic certificates", "domains", o.Domains, "cache", cache)
		return cfg, m.HTTPHandler(redirect), nil
	default:
		if o.CertFile == "" || o.KeyFile == "" {
			return nil, nil, errors.New("-tls-cert and -tls-key must be set together")
		}
		r := &certReloader{certFile: o.CertFile, keyFile: o.KeyFile}
		if _, err := r.load(); err != nil {
			return nil, nil, err
		}
		log.Info("tls: certificate files", "cert", o.CertFile)
		return &tls.Config{
			MinVersion:     tls.VersionTLS12,
			GetCertificate: r.get,
			NextProtos:     []string{"h2", "http/1.1"},
		}, redirect, nil
	}
}

// redirectToHTTPS sends plain-HTTP requests to the same URL over HTTPS.
func redirectToHTTPS(httpsAddr string) http.Handler {
	_, port, _ := net.SplitHostPort(httpsAddr)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if port != "" && port != "443" {
			host = net.JoinHostPort(host, port)
		}
		http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusMovedPermanently)
	})
}

// certReloader serves a certificate from files and picks up renewed files
// (e.g. from certbot) without a restart. Files are checked at most every
// 30 seconds.
type certReloader struct {
	certFile, keyFile string

	mu      sync.Mutex
	cert    *tls.Certificate
	mod     time.Time
	checked time.Time
}

func (r *certReloader) load() (*tls.Certificate, error) {
	c, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return nil, fmt.Errorf("load TLS certificate: %w", err)
	}
	r.cert = &c
	if st, err := os.Stat(r.certFile); err == nil {
		r.mod = st.ModTime()
	}
	return r.cert, nil
}

func (r *certReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Since(r.checked) > 30*time.Second {
		r.checked = time.Now()
		if st, err := os.Stat(r.certFile); err == nil && st.ModTime().After(r.mod) {
			if _, err := r.load(); err != nil {
				return r.cert, nil // keep serving the old certificate
			}
		}
	}
	return r.cert, nil
}

// hostPolicy allows the configured domains plus, when set, the names
// o.Allow accepts.
func hostPolicy(o TLSOptions) autocert.HostPolicy {
	fixed := autocert.HostWhitelist(o.Domains...)
	return func(ctx context.Context, host string) error {
		err := fixed(ctx, host)
		if err != nil && o.Allow != nil && o.Allow(strings.ToLower(host)) {
			return nil
		}
		return err
	}
}
