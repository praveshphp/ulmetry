// Package wordpress embeds the Ulmetry WordPress plugin (wordpress/ulmetry)
// and serves it as a zip at /download/ulmetry-wordpress.zip, so the server
// that receives the data also hands out the plugin.
package wordpress

import (
	"archive/zip"
	"bytes"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"sync"
	"time"
)

//go:embed all:ulmetry
var plugin embed.FS

// ZipName is the download's file name.
const ZipName = "ulmetry-wordpress.zip"

var (
	once    sync.Once
	zipped  []byte
	zipErr  error
	builtAt = time.Now()
)

// Zip returns the plugin as a zip with an "ulmetry/" top folder (the
// layout WordPress's "Upload Plugin" expects). It is built once.
func Zip() ([]byte, error) {
	once.Do(func() {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		zipErr = fs.WalkDir(plugin, "ulmetry", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := plugin.ReadFile(p)
			if err != nil {
				return err
			}
			hdr := &zip.FileHeader{Name: path.Clean(p), Method: zip.Deflate, Modified: builtAt}
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			_, err = w.Write(data)
			return err
		})
		if err := zw.Close(); zipErr == nil {
			zipErr = err
		}
		zipped = buf.Bytes()
	})
	return zipped, zipErr
}

// Register adds GET /download/ulmetry-wordpress.zip.
func Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /download/"+ZipName, func(w http.ResponseWriter, r *http.Request) {
		data, err := Zip()
		if err != nil {
			http.Error(w, "plugin unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+ZipName+`"`)
		http.ServeContent(w, r, ZipName, builtAt, bytes.NewReader(data))
	})
}
