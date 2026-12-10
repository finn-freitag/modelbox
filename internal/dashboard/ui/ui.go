// Package ui serves the embedded web UI (React SPA).
//
// The Docker build copies web/dist into internal/dashboard/ui/dist before
// `go build`; local builds without a UI build serve a small placeholder page.
// Unknown paths fall back to index.html (client-side routing); hashed files
// under /assets/ are cached immutably.
package ui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var dist embed.FS

const placeholder = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>modelbox</title></head>
<body><h1>modelbox</h1><p>The web UI is not included in this build. Build it with <code>npm ci &amp;&amp; npm run build</code> in
<code>web/</code> and copy <code>web/dist</code> to <code>internal/dashboard/ui/dist</code> before <code>go build</code>
(the Docker image does this). The APIs under <code>/api/v1</code>, <code>/v1</code> and <code>/mcp</code> work without it.</p></body></html>`

// Handler returns the UI handler.
func Handler() http.Handler {
	root, _ := fs.Sub(dist, "dist")
	index, err := fs.ReadFile(root, "index.html")
	hasUI := err == nil
	files := http.FileServer(http.FS(root))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hasUI {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write([]byte(placeholder))
			return
		}
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if p != "" && p != "index.html" && !strings.HasPrefix(path.Base(p), ".") {
			if st, err := fs.Stat(root, p); err == nil && !st.IsDir() {
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "no-cache")
				}
				files.ServeHTTP(w, r)
				return
			}
			if strings.HasPrefix(p, "assets/") {
				http.NotFound(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	})
}

// Available reports whether a UI build is embedded.
func Available() bool {
	_, err := fs.Stat(dist, "dist/index.html")
	return err == nil
}
