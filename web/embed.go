// Package web embeds the built dashboard (web/dist, produced by `make web`)
// into the server binary and serves it as a single-page app.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// The go:embed directive below makes the compiler copy web/dist into the
// binary. "all:" includes dotfiles, so the committed dist/.gitkeep keeps the
// directory non-empty and the build working before `make web` has run.
//
//go:embed all:dist
var distFS embed.FS

const notBuilt = `<!doctype html><meta charset="utf-8"><title>Ulmetry</title>
<body style="font-family:system-ui;padding:2rem"><h1>Ulmetry</h1>
<p>The dashboard has not been built yet. Run <code>make web</code>, then rebuild the server.</p>
<p>The API is available under <code>/api/v1</code>.</p></body>`

// Handler serves static files from dist. Unknown paths get index.html so
// client-side routes (/hosts/3) work on reload.
func Handler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic(err) // cannot happen: "dist" is embedded above
	}
	index, err := fs.ReadFile(sub, "index.html")
	built := err == nil
	files := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !built {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(notBuilt))
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name != "" && name != "index.html" {
			if st, err := fs.Stat(sub, name); err == nil && !st.IsDir() {
				if strings.HasPrefix(name, "assets/") {
					// Vite puts a content hash in asset file names, so they
					// can be cached forever.
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(index)
	})
}
