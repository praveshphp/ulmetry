// Package agentdist serves the agent installer: GET /install.sh and the
// agent binaries it downloads (GET /download/ulm-agent-linux-<arch>).
//
//	curl -sSL https://<server>/install.sh | sudo sh -s <INGEST_KEY>
package agentdist

import (
	"bytes"
	_ "embed"
	"net/http"
	"strings"
	"text/template"
	"time"
)

//go:embed install.sh.tmpl
var installTmpl string

var tmpl = template.Must(template.New("install").Parse(installTmpl))

// Handler serves the installer. publicURL, if set, is the address agents
// should use; otherwise it is taken from the request.
type Handler struct {
	PublicURL string
	Version   string
	started   time.Time
}

// New creates a Handler.
func New(publicURL, version string) *Handler {
	return &Handler{PublicURL: strings.TrimRight(publicURL, "/"), Version: version, started: time.Now()}
}

// Register adds the routes.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /install.sh", h.script)
	mux.HandleFunc("GET /download/{file}", h.download)
}

// serverURL is the base URL the installed agent will report to.
func (h *Handler) serverURL(r *http.Request) string {
	if h.PublicURL != "" {
		return h.PublicURL
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (h *Handler) script(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	data := map[string]any{"Server": h.serverURL(r), "Version": h.Version, "Embedded": embedded}
	if err := tmpl.Execute(&buf, data); err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(buf.Bytes())
}

func (h *Handler) download(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if name != "ulm-agent-linux-amd64" && name != "ulm-agent-linux-arm64" {
		http.NotFound(w, r)
		return
	}
	f, err := binaries.Open("bin/" + name)
	if err != nil {
		http.Error(w, "this server build has no agent binaries: install a release build (make release), or copy ulm-agent manually", http.StatusNotFound)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	// embed.FS files implement io.ReadSeeker, which ServeContent needs for
	// Range requests and Content-Length.
	http.ServeContent(w, r, name, h.started, f.(interface {
		Read([]byte) (int, error)
		Seek(int64, int) (int64, error)
	}))
}
