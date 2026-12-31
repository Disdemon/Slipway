// Package webui serves the dashboard: the React app in web/, which
// `make web` builds into dist/ for slipd to embed (ADR-008).
package webui

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

//go:embed all:dist
var dist embed.FS

// csp lets the dashboard load only its own scripts, styles and data. Forms
// post only to the dashboard, and to formTargets.
func csp(formTargets []string) string {
	return "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; " +
		"connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action " +
		strings.Join(append([]string{"'self'"}, formTargets...), " ") + "; object-src 'none'"
}

// GitHub is where the dashboard posts a GitHub App's manifest (ADR-011).
const GitHub = "https://github.com"

// Handler serves the dashboard. Paths that are not files get index.html, so
// the app's own routes load on a reload. Without a built dashboard it serves
// a page that says how to build one. formTargets are the origins besides
// its own that its forms may post to, such as GitHub.
func Handler(formTargets ...string) http.Handler {
	files, _ := fs.Sub(dist, "dist")
	return handler(files, formTargets...)
}

func handler(files fs.FS, formTargets ...string) http.Handler {
	policy := csp(formTargets)
	index, err := fs.ReadFile(files, "index.html")
	if err != nil {
		index = []byte(notBuilt)
	}
	fileServer := http.FileServerFS(files)
	zipped := &gzipped{files: files}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name != "" && name != "index.html" {
			if st, err := fs.Stat(files, name); err == nil && !st.IsDir() {
				if strings.HasPrefix(name, "assets/") {
					// Vite puts a hash of the content in every asset's name.
					h.Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					// The rest keeps its name, and may change with an upgrade.
					h.Set("Cache-Control", "no-cache")
				}
				if zipped.serve(w, r, name) {
					return
				}
				fileServer.ServeHTTP(w, r)
				return
			}
			if path.Ext(name) != "" {
				http.NotFound(w, r)
				return
			}
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	})
}

// gzipped serves the scripts and styles compressed, each compressed once.
type gzipped struct {
	files fs.FS
	done  sync.Map // name → func() []byte
}

func (g *gzipped) serve(w http.ResponseWriter, r *http.Request, name string) bool {
	kind := map[string]string{".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".svg": "image/svg+xml"}[path.Ext(name)]
	if kind == "" {
		return false
	}
	w.Header().Set("Vary", "Accept-Encoding")
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		return false
	}
	body, _ := g.done.LoadOrStore(name, sync.OnceValue(func() []byte {
		data, err := fs.ReadFile(g.files, name)
		if err != nil {
			return nil
		}
		var b bytes.Buffer
		z, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
		_, _ = z.Write(data)
		_ = z.Close()
		return b.Bytes()
	}))
	data := body.(func() []byte)()
	if data == nil {
		return false
	}
	h := w.Header()
	h.Set("Content-Type", kind)
	h.Set("Content-Encoding", "gzip")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
	return true
}

const notBuilt = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Slipway</title></head>
<body>
<h1>Slipway</h1>
<p>This slipd was built without the dashboard. Build it with <code>make web</code>
and then build slipd again. The API and the <code>slip</code> CLI work either way.</p>
</body></html>
`
