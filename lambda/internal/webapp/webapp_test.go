package webapp

import (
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
