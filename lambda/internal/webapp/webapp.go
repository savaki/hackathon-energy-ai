// Package webapp serves the built Svelte frontend, embedded into the binary
// so pages and API share one origin (session cookies depend on this).
// scripts/build-lambda.sh copies web/dist into dist/ before compiling and
// refuses to produce a deployable binary when the frontend has not been built.
package webapp

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var distFS embed.FS

// Handler serves the embedded files, falling back to index.html for pathless
// routes so client-side routing works.
func Handler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic(err) // the embed directive guarantees dist exists
	}
	return handler(sub)
}

func handler(dist fs.FS) http.Handler {
	fileServer := http.FileServerFS(dist)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}

		if _, err := fs.Stat(dist, name); err != nil {
			if _, err := fs.Stat(dist, "index.html"); err != nil {
				http.Error(w, "web app not embedded in this build; run scripts/build-web.sh then rebuild", http.StatusNotFound)
				return
			}
			http.ServeFileFS(w, r, dist, "index.html")
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}
