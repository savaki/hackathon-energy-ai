package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

func TestClient_Do_304_returns_NotModified_with_no_body(t *testing.T) {
	t.Parallel()
	var gotINM, gotIMS string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotINM = r.Header.Get("If-None-Match")
		gotIMS = r.Header.Get("If-Modified-Since")
		w.Header().Set("ETag", `"v1"`)
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	state := newFakeState()
	const key = "ercot.gis:index"
	stored := core.Validator{
		ETag:         `"v1"`,
		LastModified: "Wed, 21 Oct 2026 07:28:00 GMT",
		ContentHash:  "deadbeef",
		FetchedAt:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	if err := state.PutValidator(context.Background(), key, stored); err != nil {
		t.Fatal(err)
	}

	c, deps := newTestClient(t, func(cfg *Config) { cfg.State = state })
	req := newReq(srv.URL + "/reports")
	req.ConditionalKey = key

	resp, err := c.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if gotINM != `"v1"` {
		t.Errorf("If-None-Match = %q, want %q", gotINM, `"v1"`)
	}
	if gotIMS != stored.LastModified {
		t.Errorf("If-Modified-Since = %q, want %q", gotIMS, stored.LastModified)
	}
	if !resp.NotModified {
		t.Error("NotModified = false on a 304")
	}
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("StatusCode = %d, want 304", resp.StatusCode)
	}
	if len(resp.Body) != 0 {
		t.Errorf("Body = %q, want empty on a 304", resp.Body)
	}

	// The stored validator is refreshed so freshness confirmations are visible,
	// and the content hash survives.
	got, ok := state.validator(key)
	if !ok {
		t.Fatal("validator vanished")
	}
	if got.ContentHash != "deadbeef" {
		t.Errorf("ContentHash = %q, want the previously stored hash", got.ContentHash)
	}
	if !got.FetchedAt.Equal(deps.clock.Now()) {
		t.Errorf("FetchedAt = %v, want refreshed to %v", got.FetchedAt, deps.clock.Now())
	}
}

func TestClient_Do_200_persists_validator_and_content_hash(t *testing.T) {
	t.Parallel()
	const body = "agreement,capacity\nA-1,200"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `W/"abc"`)
		w.Header().Set("Last-Modified", "Wed, 21 Oct 2026 07:28:00 GMT")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	state := newFakeState()
	c, deps := newTestClient(t, func(cfg *Config) { cfg.State = state })
	req := newReq(srv.URL + "/data.csv")
	req.ConditionalKey = "k"

	resp, err := c.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if resp.NotModified {
		t.Error("NotModified = true on a first fetch with no stored hash")
	}

	sum := sha256.Sum256([]byte(body))
	wantHash := hex.EncodeToString(sum[:])
	got, ok := state.validator("k")
	if !ok {
		t.Fatal("no validator stored")
	}
	if got.ETag != `W/"abc"` {
		t.Errorf("ETag = %q", got.ETag)
	}
	if got.LastModified != "Wed, 21 Oct 2026 07:28:00 GMT" {
		t.Errorf("LastModified = %q", got.LastModified)
	}
	if got.ContentHash != wantHash {
		t.Errorf("ContentHash = %q, want sha256 hex %q", got.ContentHash, wantHash)
	}
	if !got.FetchedAt.Equal(deps.clock.Now()) {
		t.Errorf("FetchedAt = %v", got.FetchedAt)
	}
}

func TestClient_Do_unchanged_content_hash_reports_NotModified_without_validators(t *testing.T) {
	t.Parallel()
	// The case that matters for government sites: no ETag, no Last-Modified,
	// identical bytes on every fetch.
	const body = "<html>same as yesterday</html>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	state := newFakeState()
	c, _ := newTestClient(t, func(cfg *Config) { cfg.State = state })
	req := newReq(srv.URL + "/filings")
	req.ConditionalKey = "puct:filings"

	first, err := c.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("first Do: %v", err)
	}
	if first.NotModified {
		t.Fatal("first fetch must not report NotModified")
	}

	second, err := c.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("second Do: %v", err)
	}
	if !second.NotModified {
		t.Error("identical bytes with no validators must report NotModified")
	}
	if string(second.Body) != body {
		t.Errorf("Body = %q; the body is still returned so callers may use it", second.Body)
	}
}

func TestClient_Do_changed_content_reports_modified(t *testing.T) {
	t.Parallel()
	bodies := []string{"one", "two"}
	hits := newCounter()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.inc("all")
		_, _ = w.Write([]byte(bodies[min(n-1, len(bodies)-1)]))
	}))
	defer srv.Close()

	state := newFakeState()
	c, _ := newTestClient(t, func(cfg *Config) { cfg.State = state })
	req := newReq(srv.URL)
	req.ConditionalKey = "k"

	if _, err := c.Do(context.Background(), req); err != nil {
		t.Fatalf("first Do: %v", err)
	}
	second, err := c.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("second Do: %v", err)
	}
	if second.NotModified {
		t.Error("changed bytes must not report NotModified")
	}
	if string(second.Body) != "two" {
		t.Errorf("Body = %q, want %q", second.Body, "two")
	}
}

func TestClient_Do_without_conditional_key_touches_no_state(t *testing.T) {
	t.Parallel()
	var sawConditional bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" {
			sawConditional = true
		}
		w.Header().Set("ETag", `"x"`)
		_, _ = w.Write([]byte("body"))
	}))
	defer srv.Close()

	state := newFakeState()
	c, _ := newTestClient(t, func(cfg *Config) { cfg.State = state })
	if _, err := c.Do(context.Background(), newReq(srv.URL)); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if sawConditional {
		t.Error("conditional headers sent without a ConditionalKey")
	}
	if state.putCount() != 0 {
		t.Errorf("PutValidator called %d times, want 0", state.putCount())
	}
}

func TestClient_Do_nil_state_store_ignores_conditional_key(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("body"))
	}))
	defer srv.Close()

	c, _ := newTestClient(t, nil) // State is nil
	req := newReq(srv.URL)
	req.ConditionalKey = "k"
	resp, err := c.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("a nil StateStore must not break fetching: %v", err)
	}
	if resp.NotModified {
		t.Error("NotModified = true with no state to compare against")
	}
}

func TestClient_Do_state_store_errors_do_not_fail_the_fetch(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("body"))
	}))
	defer srv.Close()

	state := newFakeState()
	state.getErr = errors.New("dynamodb throttled")
	state.putErr = errors.New("dynamodb throttled")

	c, _ := newTestClient(t, func(cfg *Config) { cfg.State = state })
	req := newReq(srv.URL)
	req.ConditionalKey = "k"
	resp, err := c.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("a StateStore failure is an optimisation loss, not a fetch failure: %v", err)
	}
	if string(resp.Body) != "body" {
		t.Errorf("Body = %q", resp.Body)
	}
}

func TestClient_Do_validators_survive_redirects(t *testing.T) {
	t.Parallel()
	var finalINM string
	mux := http.NewServeMux()
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/b", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		finalINM = r.Header.Get("If-None-Match")
		w.WriteHeader(http.StatusNotModified)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	state := newFakeState()
	if err := state.PutValidator(context.Background(), "k", core.Validator{ETag: `"e"`}); err != nil {
		t.Fatal(err)
	}
	c, _ := newTestClient(t, func(cfg *Config) { cfg.State = state })
	req := newReq(srv.URL + "/a")
	req.ConditionalKey = "k"

	resp, err := c.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if finalINM != `"e"` {
		t.Errorf("If-None-Match on the redirect target = %q, want %q", finalINM, `"e"`)
	}
	if !resp.NotModified {
		t.Error("NotModified = false")
	}
	if resp.FinalURL != srv.URL+"/b" {
		t.Errorf("FinalURL = %q", resp.FinalURL)
	}
}
