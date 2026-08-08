package tceq_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/fetch"
	"github.com/matt/energy-crawler/internal/sources/tceq"
)

// makeJWT builds an unsigned-but-well-formed JWT whose exp claim is at exp.
// The signature is not verified by anything, here or in production: it is an
// anonymous token handed to us by the issuer over TLS, and the only thing read
// from it is a scheduling hint.
func makeJWT(exp time.Time) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS512"}`))
	payload, _ := json.Marshal(map[string]any{"sub": "psp-frontend", "exp": exp.Unix()})
	return hdr + "." + base64.RawURLEncoding.EncodeToString(payload) + ".c2ln"
}

// tokenServer serves tokens and counts how many were issued.
type tokenServer struct {
	*httptest.Server
	issued atomic.Int64
	// body is served verbatim once useBody is set. The flag is separate from
	// the string because "" is itself a body worth testing.
	body    string
	useBody bool
	exp     time.Time
	mu      sync.Mutex
}

func newTokenServer(exp time.Time) *tokenServer {
	ts := &tokenServer{exp: exp}
	ts.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ts.issued.Add(1)
		ts.mu.Lock()
		body, useBody, exp := ts.body, ts.useBody, ts.exp
		ts.mu.Unlock()
		w.Header().Set("Content-Type", "text/plain;charset=UTF-8")
		if useBody {
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = w.Write([]byte(makeJWT(exp)))
	}))
	return ts
}

func (ts *tokenServer) setBody(s string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.body, ts.useBody = s, true
}

// newTokenSource wires a TokenSource to a test server and a controllable clock.
func newTokenSource(t *testing.T, url string, clk *fixedClock, cfg tceq.TokenConfig) *tceq.TokenSource {
	t.Helper()
	cfg.URL = url
	return tceq.NewTokenSource(fetch.New(fetch.Config{
		DisableRobots: true, Clock: clk, MaxAttempts: 1,
		DefaultRate: fetch.HostRate{RequestsPerSecond: 1000, Burst: 1000},
	}), clk, cfg)
}

func TestTokenSource_bareJWTAsTextPlain(t *testing.T) {
	t.Parallel()
	// The verified live shape: a bare JWT served as text/plain, NOT JSON.
	srv := newTokenServer(testTime.Add(24 * time.Hour))
	defer srv.Close()
	clk := newClock(testTime)
	ts := newTokenSource(t, srv.URL, clk, tceq.TokenConfig{})

	tok, err := ts.Get(context.Background())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if strings.Count(tok, ".") != 2 {
		t.Errorf("token %q is not a three-segment JWT", tok)
	}
	if strings.HasPrefix(tok, "{") {
		t.Error("token was not unwrapped from a JSON body")
	}
	exp, ok := ts.Expiry()
	if !ok {
		t.Fatal("no token cached")
	}
	// 24 hours, as observed live — not the "short-lived" the spec claims.
	if got := exp.Sub(testTime); got != 24*time.Hour {
		t.Errorf("expiry is %v after now, want 24h read from the exp claim", got)
	}
}

func TestTokenSource_isCachedUntilRefreshWindow(t *testing.T) {
	t.Parallel()
	srv := newTokenServer(testTime.Add(24 * time.Hour))
	defer srv.Close()
	clk := newClock(testTime)
	ts := newTokenSource(t, srv.URL, clk, tceq.TokenConfig{RefreshBefore: 5 * time.Minute})

	for range 5 {
		if _, err := ts.Get(context.Background()); err != nil {
			t.Fatalf("Get: %v", err)
		}
	}
	if n := srv.issued.Load(); n != 1 {
		t.Errorf("issued %d tokens for 5 Gets, want 1 — the token must be cached", n)
	}

	// Still outside the refresh window.
	clk.Advance(23 * time.Hour)
	if _, err := ts.Get(context.Background()); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if n := srv.issued.Load(); n != 1 {
		t.Errorf("issued %d tokens, want still 1", n)
	}

	// Inside the 5-minute refresh window: pre-emptive refresh.
	clk.Advance(56 * time.Minute)
	if _, err := ts.Get(context.Background()); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if n := srv.issued.Load(); n != 2 {
		t.Errorf("issued %d tokens, want 2 — expiry was within RefreshBefore", n)
	}
}

func TestTokenSource_invalidateForcesRefetch(t *testing.T) {
	t.Parallel()
	srv := newTokenServer(testTime.Add(24 * time.Hour))
	defer srv.Close()
	clk := newClock(testTime)
	ts := newTokenSource(t, srv.URL, clk, tceq.TokenConfig{})

	if _, err := ts.Get(context.Background()); err != nil {
		t.Fatalf("Get: %v", err)
	}
	ts.Invalidate()
	if _, ok := ts.Expiry(); ok {
		t.Error("Expiry still reports a cached token after Invalidate")
	}
	if _, err := ts.Get(context.Background()); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if n := srv.issued.Load(); n != 2 {
		t.Errorf("issued %d tokens, want 2 after Invalidate", n)
	}
}

func TestTokenSource_undecodableExpFallsBackToAssumedTTL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
	}{
		{"not a JWT at all", "opaque-token-value"},
		{"two segments only", "aGVhZGVy.cGF5bG9hZA"},
		{"payload is not base64", "aGRy.!!!not-base64!!!.c2ln"},
		{"payload has no exp", "aGRy." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"x"}`)) + ".c2ln"},
		{"exp is zero", "aGRy." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":0}`)) + ".c2ln"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTokenServer(time.Time{})
			defer srv.Close()
			srv.setBody(tt.body)
			clk := newClock(testTime)
			ts := newTokenSource(t, srv.URL, clk, tceq.TokenConfig{AssumedTTL: 30 * time.Minute})

			if _, err := ts.Get(context.Background()); err != nil {
				t.Fatalf("Get: %v", err)
			}
			exp, ok := ts.Expiry()
			if !ok {
				t.Fatal("no token cached")
			}
			// Never permanent: an unreadable exp must expire soon, not never.
			if got := exp.Sub(testTime); got != 30*time.Minute {
				t.Errorf("expiry is %v out, want the 30m AssumedTTL", got)
			}
		})
	}
}

func TestTokenSource_jsonWrappedTokenIsTolerated(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
		want string
	}{
		{"token field", `{"token":"abc.def.ghi"}`, "abc.def.ghi"},
		{"access_token field", `{"access_token":"abc.def.ghi"}`, "abc.def.ghi"},
		{"accessToken field", `{"accessToken":"abc.def.ghi"}`, "abc.def.ghi"},
		{"jwt field", `{"jwt":"abc.def.ghi"}`, "abc.def.ghi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTokenServer(time.Time{})
			defer srv.Close()
			srv.setBody(tt.body)
			ts := newTokenSource(t, srv.URL, newClock(testTime), tceq.TokenConfig{})
			got, err := ts.Get(context.Background())
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if got != tt.want {
				t.Errorf("token = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTokenSource_rejectsUnusableBodies(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
	}{
		{"empty body", ""},
		{"whitespace only", "   \n\t "},
		{"JSON without a token field", `{"message":"service unavailable"}`},
		{"an HTML error page", "<html><body>503</body></html>\n<p>oops</p>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTokenServer(time.Time{})
			defer srv.Close()
			srv.setBody(tt.body)
			ts := newTokenSource(t, srv.URL, newClock(testTime), tceq.TokenConfig{})
			// An empty token would be sent as "Bearer " and fail with an opaque
			// 403; failing here names the real problem.
			if _, err := ts.Get(context.Background()); !errors.Is(err, tceq.ErrToken) {
				t.Errorf("err = %v, want ErrToken", err)
			}
		})
	}
}

func TestTokenSource_concurrentGetsAreRaceFree(t *testing.T) {
	t.Parallel()
	srv := newTokenServer(testTime.Add(24 * time.Hour))
	defer srv.Close()
	ts := newTokenSource(t, srv.URL, newClock(testTime), tceq.TokenConfig{})

	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := ts.Get(context.Background()); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Get: %v", err)
	}
	if n := srv.issued.Load(); n != 1 {
		t.Errorf("issued %d tokens for 20 concurrent Gets, want 1", n)
	}
}

func TestTokenSource_httpFailureIsReported(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	ts := newTokenSource(t, srv.URL, newClock(testTime), tceq.TokenConfig{})
	if _, err := ts.Get(context.Background()); !errors.Is(err, tceq.ErrToken) {
		t.Errorf("err = %v, want ErrToken", err)
	}
}

func TestTokenSource_nilDependencies(t *testing.T) {
	t.Parallel()
	clk := newClock(testTime)
	if _, err := tceq.NewTokenSource(nil, clk, tceq.TokenConfig{}).Get(context.Background()); !errors.Is(err, tceq.ErrToken) {
		t.Errorf("nil HTTP client: err = %v, want ErrToken", err)
	}
	srv := newTokenServer(testTime.Add(time.Hour))
	defer srv.Close()
	httpc := fetch.New(fetch.Config{DisableRobots: true, MaxAttempts: 1})
	if _, err := tceq.NewTokenSource(httpc, nil, tceq.TokenConfig{URL: srv.URL}).Get(context.Background()); !errors.Is(err, tceq.ErrToken) {
		t.Errorf("nil clock: err = %v, want ErrToken", err)
	}
}

func TestAppNameConstant(t *testing.T) {
	t.Parallel()
	if tceq.AppName != "psp-frontend" {
		t.Errorf("AppName = %q, want psp-frontend", tceq.AppName)
	}
	if !strings.Contains(tceq.DefaultTokenURL, "appName=psp-frontend") {
		t.Errorf("DefaultTokenURL %q is missing the appName query parameter", tceq.DefaultTokenURL)
	}
}

var _ = fmt.Sprint
