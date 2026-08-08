// Package webapp serves the built Svelte frontend, embedded into the binary
// so pages and API ship as one application on one origin.
// scripts/build-lambda.sh copies web/dist into dist/ before compiling and
// refuses to produce a deployable binary when the frontend has not been built.
package webapp

import (
	"context"
	"embed"
	"io"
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

// LiveGetter fetches a live data object by key (e.g. from the S3 data bucket).
type LiveGetter func(ctx context.Context, key string) (io.ReadCloser, error)

// HandlerWithLive serves the data JSON payloads (radar page data, origination
// feed, /data/*) through get so the scheduled pipeline can refresh them
// without a redeploy. Everything else — and any live fetch failure — falls
// back to the embedded build. A nil get is equivalent to Handler().
func HandlerWithLive(get LiveGetter) http.Handler {
	base := Handler()
	if get == nil {
		return base
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key, ok := liveKey(r.URL.Path); ok {
			if body, err := get(r.Context(), key); err == nil {
				defer body.Close()
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Cache-Control", "public, max-age=60")
				io.Copy(w, body)
				return
			}
		}
		base.ServeHTTP(w, r)
	})
}

// liveKey maps a request path to its object key under the site/ prefix the
// pipeline publishes to; ok is false for paths that are not live data.
func liveKey(p string) (string, bool) {
	p = path.Clean(p)
	switch p {
	case "/page-data.json", "/origination-data.json":
		return "site" + p, true
	}
	if strings.HasPrefix(p, "/data/") && strings.HasSuffix(p, ".json") && !strings.Contains(p, "..") {
		return "site" + p, true
	}
	return "", false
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
