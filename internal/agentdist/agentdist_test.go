package agentdist

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInstallScript(t *testing.T) {
	mux := http.NewServeMux()
	New("", "v1.2.3").Register(mux)

	r := httptest.NewRequest("GET", "/install.sh", nil)
	r.Host = "ingest.example.com"
	r.TLS = &tls.ConnectionState{}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `SERVER="https://ingest.example.com"`) || !strings.Contains(body, "v1.2.3") {
		t.Fatalf("script: %d\n%s", w.Code, body[:min(300, len(body))])
	}
	if strings.Contains(body, "{{") {
		t.Error("unrendered template markers")
	}
	if !embedded && !strings.Contains(body, "has no agent binaries") {
		t.Error("dev build script should explain missing binaries")
	}

	// -public-url wins over the request's host.
	mux2 := http.NewServeMux()
	New("https://app.example.com/", "v1").Register(mux2)
	w = httptest.NewRecorder()
	mux2.ServeHTTP(w, httptest.NewRequest("GET", "/install.sh", nil))
	if !strings.Contains(w.Body.String(), `SERVER="https://app.example.com"`) {
		t.Error("public URL not used")
	}
}

func TestDownload(t *testing.T) {
	mux := http.NewServeMux()
	New("", "v1").Register(mux)
	for path, want := range map[string]int{"/download/ulm-agent-linux-amd64": 200, "/download/../../etc/passwd": 404, "/download/other": 404} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if !embedded && path == "/download/ulm-agent-linux-amd64" {
			want = 404 // dev builds carry no binaries
		}
		if strings.Contains(path, "..") {
			if w.Code == 200 { // ServeMux redirects to the cleaned path; never serve
				t.Errorf("%s served a file", path)
			}
			continue
		}
		if w.Code != want {
			t.Errorf("%s = %d, want %d", path, w.Code, want)
		}
	}
}
