package webapp

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHandlerServesFrontend(t *testing.T) {
	dist := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><div id=\"app\"></div>")},
		"assets/app.js": {Data: []byte("console.log('app')")},
	}
	h := handler(dist)

	for _, tc := range []struct {
		name        string
		path        string
		wantBody    string
		contentType string
	}{
		{name: "root", path: "/", wantBody: "<div id=\"app\"></div>", contentType: "text/html"},
		{name: "asset", path: "/assets/app.js", wantBody: "console.log('app')", contentType: "text/javascript"},
		{name: "SPA route", path: "/projects/ranger-creek", wantBody: "<div id=\"app\"></div>", contentType: "text/html"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, tc.path, nil))

			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rr.Code, http.StatusOK)
			}
			if !strings.Contains(rr.Body.String(), tc.wantBody) {
				t.Fatalf("body = %q, want it to contain %q", rr.Body.String(), tc.wantBody)
			}
			if got := rr.Header().Get("Content-Type"); !strings.HasPrefix(got, tc.contentType) {
				t.Fatalf("content type = %q, want prefix %q", got, tc.contentType)
			}
		})
	}
}

func TestLiveKey(t *testing.T) {
	for _, tc := range []struct {
		path string
		want string // "" means the path is not live data
	}{
		{path: "/page-data.json", want: "site/page-data.json"},
		{path: "/origination-data.json", want: "site/origination-data.json"},
		{path: "/data/meet.json", want: "site/data/meet.json"},
		{path: "/data/projects/aurelius-2.json", want: "site/data/projects/aurelius-2.json"},
		{path: "/", want: ""},
		{path: "/assets/app.js", want: ""},
		{path: "/radar/project/prj_1", want: ""},
		{path: "/data/notes.txt", want: ""},
		// Traversal must not be able to address objects outside site/.
		{path: "/data/../../secrets.json", want: ""},
	} {
		t.Run(tc.path, func(t *testing.T) {
			got, ok := liveKey(tc.path)
			if tc.want == "" {
				if ok {
					t.Fatalf("liveKey(%q) = %q, want not live", tc.path, got)
				}
				return
			}
			if !ok || got != tc.want {
				t.Fatalf("liveKey(%q) = %q/%v, want %q/true", tc.path, got, ok, tc.want)
			}
		})
	}
}

func TestHandlerWithLiveFallsBackToEmbedded(t *testing.T) {
	// A nil getter must behave exactly like the plain embedded handler, and a
	// failing fetch must fall through rather than surface the error: the
	// pipeline publishing late should degrade to stale data, never to a 5xx.
	failing := func(context.Context, string) (io.ReadCloser, error) {
		return nil, errors.New("object not found")
	}
	for name, get := range map[string]LiveGetter{"nil getter": nil, "failing getter": failing} {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			HandlerWithLive(get).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/page-data.json", nil))
			if rr.Code == http.StatusInternalServerError {
				t.Fatalf("status = %d, want the embedded build to serve instead", rr.Code)
			}
		})
	}
}

func TestHandlerWithLiveServesLiveData(t *testing.T) {
	var asked string
	get := func(_ context.Context, key string) (io.ReadCloser, error) {
		asked = key
		return io.NopCloser(strings.NewReader(`{"live":true}`)), nil
	}
	rr := httptest.NewRecorder()
	HandlerWithLive(get).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/data/meet.json", nil))

	if asked != "site/data/meet.json" {
		t.Fatalf("fetched key = %q, want %q", asked, "site/data/meet.json")
	}
	if body := rr.Body.String(); body != `{"live":true}` {
		t.Fatalf("body = %q, want the live payload", body)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type = %q, want application/json", ct)
	}
}

func TestHandlerReportsMissingBuild(t *testing.T) {
	h := handler(fstest.MapFS{".keep": {Data: nil, Mode: fs.ModePerm}})
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))

	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rr.Code, http.StatusNotFound)
	}
	if !strings.Contains(rr.Body.String(), "web app not embedded") {
		t.Fatalf("body = %q", rr.Body.String())
	}
}
