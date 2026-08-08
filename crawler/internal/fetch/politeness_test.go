package fetch

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// Regression tests for defects found in review.

func TestClient_Do_gzip_responses_are_transparently_decoded(t *testing.T) {
	t.Parallel()
	const plain = "agreement,capacity\nA-1,200\n"
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(plain)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	compressed := buf.Bytes()

	var sawAcceptEncoding string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAcceptEncoding = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "text/csv")
		_, _ = w.Write(compressed)
	}))
	defer srv.Close()

	c, _ := newTestClient(t, nil)
	resp, err := c.Do(context.Background(), newReq(srv.URL+"/data.csv"))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if sawAcceptEncoding == "" {
		t.Error("net/http should have offered gzip on its own")
	}
	if string(resp.Body) != plain {
		t.Errorf("Body = %q, want the decompressed payload %q", resp.Body, plain)
	}
}

func TestClient_Do_gzip_body_is_capped_after_decompression(t *testing.T) {
	t.Parallel()
	// A small compressed payload that expands past the cap must still be
	// refused: the cap protects memory, which is consumed after inflation.
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(bytes.Repeat([]byte("a"), 1<<20)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	compressed := buf.Bytes()
	if len(compressed) > 4096 {
		t.Fatalf("test setup: compressed payload is %d bytes, expected it to be tiny", len(compressed))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(compressed)
	}))
	defer srv.Close()

	c, _ := newTestClient(t, func(cfg *Config) { cfg.MaxBodyBytes = 8192 })
	_, err := c.Do(context.Background(), newReq(srv.URL))
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge for a decompression bomb", err)
	}
}

func TestClient_Do_host_header_override_reaches_the_wire(t *testing.T) {
	t.Parallel()
	var gotHost string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
	}))
	defer srv.Close()

	c, _ := newTestClient(t, nil)
	req := newReq(srv.URL + "/x")
	req.Headers = map[string]string{"Host": "vhost.example"}
	if _, err := c.Do(context.Background(), req); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if gotHost != "vhost.example" {
		t.Errorf("Host = %q, want the override; a Host entry in Header is otherwise ignored by net/http", gotHost)
	}
}

func TestClient_Do_user_agent_cannot_be_blanked_by_a_caller(t *testing.T) {
	t.Parallel()
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
	}))
	defer srv.Close()

	c, _ := newTestClient(t, nil)
	req := newReq(srv.URL)
	req.Headers = map[string]string{"User-Agent": "   "}
	if _, err := c.Do(context.Background(), req); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if gotUA != c.UserAgent() {
		t.Errorf("User-Agent = %q, want the configured UA to be restored", gotUA)
	}
}

func TestClient_Do_cancellation_during_robots_fetch_is_not_cached_as_a_denial(t *testing.T) {
	t.Parallel()
	srv, hits := robotsServer(t, http.StatusOK, "User-agent: *\nAllow: /\n")
	c, deps := robotsClient(t, srv, func(cfg *Config) {
		cfg.DefaultRate = HostRate{RequestsPerSecond: 1, Burst: 1}
		cfg.MaxElapsed = time.Hour
		cfg.RobotsFailureTTL = time.Hour // a cached denial would be very visible
	})

	// Burn the host's token without triggering a robots fetch, so the next
	// request must wait in the limiter.
	bypass := newReq("http://cancelbots.example/seed")
	bypass.AllowRobotsDisallowed = true
	if _, err := c.Do(context.Background(), bypass); err != nil {
		t.Fatalf("seed request: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deps.sleeps.hook = func(n int, _ time.Duration) {
		if n == 1 {
			cancel()
		}
	}

	if _, err := c.Do(ctx, newReq("http://cancelbots.example/data")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if hits.get("/robots.txt") != 0 {
		t.Fatal("test setup: robots.txt should not have been fetched yet")
	}

	// A fresh context must be able to fetch robots.txt and proceed: the
	// cancellation must not have poisoned the cache.
	if _, err := c.Do(context.Background(), newReq("http://cancelbots.example/data")); err != nil {
		t.Fatalf("after cancellation the host must still be usable, got %v", err)
	}
	if hits.get("/robots.txt") != 1 {
		t.Errorf("robots.txt fetched %d times, want 1", hits.get("/robots.txt"))
	}
}

func TestClient_Do_polite_wait_during_robots_fetch_is_not_cached_as_a_denial(t *testing.T) {
	t.Parallel()
	srv, hits := robotsServer(t, http.StatusOK, "User-agent: *\nAllow: /\n")
	c, _ := robotsClient(t, srv, func(cfg *Config) {
		cfg.DefaultRate = HostRate{RequestsPerSecond: 0.1, Burst: 1} // one per 10s
		cfg.MaxElapsed = 2 * time.Second
		cfg.RobotsFailureTTL = time.Hour
	})

	bypass := newReq("http://budgetbots.example/seed")
	bypass.AllowRobotsDisallowed = true
	if _, err := c.Do(context.Background(), bypass); err != nil {
		t.Fatalf("seed request: %v", err)
	}

	_, err := c.Do(context.Background(), newReq("http://budgetbots.example/data"))
	if !errors.Is(err, ErrPoliteWaitExceeded) {
		t.Fatalf("err = %v, want ErrPoliteWaitExceeded", err)
	}
	if errors.Is(err, ErrRobotsDisallowed) {
		t.Error("a politeness budget shortfall must not be reported as a robots denial")
	}
	if hits.get("/robots.txt") != 0 {
		t.Error("robots.txt should not have been fetched")
	}
}

func TestClient_CheckRobots_reports_policy_without_fetching(t *testing.T) {
	t.Parallel()
	srv, hits := robotsServer(t, http.StatusOK, "User-agent: *\nDisallow: /private/\n")
	c, _ := robotsClient(t, srv, nil)

	if err := c.CheckRobots(context.Background(), "http://registry.example/public/x"); err != nil {
		t.Errorf("allowed path: %v", err)
	}
	err := c.CheckRobots(context.Background(), "http://registry.example/private/x")
	if !errors.Is(err, ErrRobotsDisallowed) {
		t.Errorf("disallowed path: err = %v, want ErrRobotsDisallowed", err)
	}
	if err := c.CheckRobots(context.Background(), "not a url"); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("err = %v, want ErrInvalidRequest", err)
	}
	if hits.get("/public/x") != 0 || hits.get("/private/x") != 0 {
		t.Error("CheckRobots must not fetch the resource itself")
	}
	if hits.get("/robots.txt") != 1 {
		t.Errorf("robots.txt fetched %d times, want 1 (cached across calls)", hits.get("/robots.txt"))
	}
}

func TestClient_Do_RetryIdempotentOnly_skips_post_retries(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		idempotentOnly bool
		wantHits       int
	}{
		{"default retries POST", false, 3},
		{"idempotent-only does not", true, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hits := newCounter()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.inc("all")
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer srv.Close()

			c, _ := newTestClient(t, func(cfg *Config) {
				cfg.MaxAttempts = 3
				cfg.RetryIdempotentOnly = tc.idempotentOnly
				cfg.MaxElapsed = time.Hour
			})
			req := newReq(srv.URL)
			req.FormValues = map[string]string{"q": "1"}
			if _, err := c.Do(context.Background(), req); !errors.Is(err, ErrBadStatus) {
				t.Fatalf("err = %v, want ErrBadStatus", err)
			}
			if hits.total() != tc.wantHits {
				t.Errorf("server hit %d times, want %d", hits.total(), tc.wantHits)
			}
		})
	}
}

func TestClient_Do_cookie_jar_carries_session_between_requests(t *testing.T) {
	t.Parallel()
	var secondCookie string
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "CFID", Value: "abc123", Path: "/"})
	})
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		if ck, err := r.Cookie("CFID"); err == nil {
			secondCookie = ck.Value
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := newTestClient(t, func(cfg *Config) { cfg.CookieJar = jar })
	if _, err := c.Do(context.Background(), newReq(srv.URL+"/login")); err != nil {
		t.Fatalf("login: %v", err)
	}
	if _, err := c.Do(context.Background(), newReq(srv.URL+"/search")); err != nil {
		t.Fatalf("search: %v", err)
	}
	if secondCookie != "abc123" {
		t.Errorf("session cookie = %q, want it carried by the jar", secondCookie)
	}
}

func TestClient_Do_no_cookie_jar_means_no_cookies(t *testing.T) {
	t.Parallel()
	var sawCookie bool
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "CFID", Value: "abc123", Path: "/"})
	})
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		_, err := r.Cookie("CFID")
		sawCookie = err == nil
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c, _ := newTestClient(t, nil)
	if _, err := c.Do(context.Background(), newReq(srv.URL+"/login")); err != nil {
		t.Fatalf("login: %v", err)
	}
	if _, err := c.Do(context.Background(), newReq(srv.URL+"/search")); err != nil {
		t.Fatalf("search: %v", err)
	}
	if sawCookie {
		t.Error("cookies were carried without a configured jar")
	}
}

func TestClient_Do_credentials_in_url_are_redacted(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("crawler", "hunter2")
	u.Path = "/secret"

	c, _ := newTestClient(t, nil)
	resp, err := c.Do(context.Background(), newReq(u.String()))
	if !errors.Is(err, ErrBadStatus) {
		t.Fatalf("err = %v, want ErrBadStatus", err)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error message leaks the password: %q", err)
	}
	if resp != nil && strings.Contains(resp.FinalURL, "hunter2") {
		t.Errorf("FinalURL leaks the password: %q", resp.FinalURL)
	}
}

func TestClient_implements_core_HTTPClient(t *testing.T) {
	t.Parallel()
	// Compile-time assertion lives in client.go; this documents the contract.
	c := New(Config{})
	if c.UserAgent() != DefaultUserAgent {
		t.Errorf("UserAgent() = %q", c.UserAgent())
	}
}

func TestNew_zero_config_is_usable(t *testing.T) {
	t.Parallel()
	c := New(Config{})
	if c.cfg.MaxAttempts != DefaultMaxAttempts {
		t.Errorf("MaxAttempts = %d, want %d", c.cfg.MaxAttempts, DefaultMaxAttempts)
	}
	if c.cfg.MaxBodyBytes != DefaultMaxBodyBytes {
		t.Errorf("MaxBodyBytes = %d, want %d", c.cfg.MaxBodyBytes, DefaultMaxBodyBytes)
	}
	if c.cfg.DefaultRate.RequestsPerSecond != DefaultRequestsPerSecond {
		t.Errorf("rate = %v, want %v", c.cfg.DefaultRate.RequestsPerSecond, DefaultRequestsPerSecond)
	}
	if c.cfg.RedirectPolicy != RedirectSameHost {
		t.Errorf("RedirectPolicy = %v, want same-host", c.cfg.RedirectPolicy)
	}
	if c.cfg.DisableRobots {
		t.Error("robots enforcement must be on by default")
	}
	want := map[string]bool{DefaultRobotsAgent: true, "ClaudeBot": true, "GPTBot": true, "CCBot": true}
	if len(c.cfg.RobotsAgents) != len(want) {
		t.Fatalf("RobotsAgents = %v", c.cfg.RobotsAgents)
	}
	for _, a := range c.cfg.RobotsAgents {
		if !want[a] {
			t.Errorf("unexpected default robots agent %q", a)
		}
	}
	if c.cfg.Clock == nil || c.cfg.sleep == nil || c.cfg.jitter == nil {
		t.Error("New must fill in the clock and the sleep/jitter seams")
	}
}

func TestConfig_negative_values_fall_back_to_defaults(t *testing.T) {
	t.Parallel()
	c := New(Config{
		MaxAttempts:  -3,
		MaxElapsed:   -time.Second,
		MaxBodyBytes: -1,
		MaxRedirects: -1,
		DefaultRate:  HostRate{RequestsPerSecond: -1, Burst: -1},
	})
	if c.cfg.MaxAttempts != DefaultMaxAttempts {
		t.Errorf("MaxAttempts = %d", c.cfg.MaxAttempts)
	}
	if c.cfg.MaxElapsed != DefaultMaxElapsed {
		t.Errorf("MaxElapsed = %v", c.cfg.MaxElapsed)
	}
	if c.cfg.MaxBodyBytes != DefaultMaxBodyBytes {
		t.Errorf("MaxBodyBytes = %d", c.cfg.MaxBodyBytes)
	}
	if c.cfg.MaxRedirects != DefaultMaxRedirects {
		t.Errorf("MaxRedirects = %d", c.cfg.MaxRedirects)
	}
	if c.cfg.DefaultRate.Burst != DefaultBurst {
		t.Errorf("Burst = %d", c.cfg.DefaultRate.Burst)
	}
}

// testLogger records structured log calls so the logging seam is exercised.
type testLogger struct {
	mu   sync.Mutex
	msgs []string
}

func (l *testLogger) record(msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, msg)
}

func (l *testLogger) Debug(msg string, _ ...any) { l.record(msg) }
func (l *testLogger) Info(msg string, _ ...any)  { l.record(msg) }
func (l *testLogger) Warn(msg string, _ ...any)  { l.record(msg) }
func (l *testLogger) Error(msg string, _ ...any) { l.record(msg) }
func (l *testLogger) With(_ ...any) core.Logger  { return l }

func (l *testLogger) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.msgs)
}

func TestClient_Do_emits_logs_when_a_logger_is_configured(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/b", http.StatusFound)
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	log := &testLogger{}
	c, _ := newTestClient(t, func(cfg *Config) { cfg.Log = log })
	if _, err := c.Do(context.Background(), newReq(srv.URL+"/a")); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if log.count() == 0 {
		t.Error("expected at least the redirect to be logged")
	}
}

func TestSleepCtx(t *testing.T) {
	t.Parallel()
	// The only wall-clock sleep in this package's tests: 1ms, to cover the
	// production sleep helper itself. Everything else uses the fake clock.
	if err := sleepCtx(context.Background(), time.Millisecond); err != nil {
		t.Errorf("sleepCtx: %v", err)
	}
	if err := sleepCtx(context.Background(), 0); err != nil {
		t.Errorf("sleepCtx(0) = %v, want nil", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepCtx(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("sleepCtx with a cancelled context = %v, want context.Canceled", err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	go cancel2()
	if err := sleepCtx(ctx2, 10*time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("sleepCtx interrupted = %v, want context.Canceled", err)
	}
}

func TestWallClock(t *testing.T) {
	t.Parallel()
	var c core.Clock = wallClock{}
	before := c.Now()
	if before.IsZero() {
		t.Error("Now() returned the zero time")
	}
	if d := c.Since(before.Add(-time.Second)); d < time.Second {
		t.Errorf("Since = %v, want at least 1s", d)
	}
}

func TestErrors_messages_and_matching(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		err      error
		sentinel error
		contains string
	}{
		{"robots rule", &RobotsDisallowedError{URL: "http://a/b", Agent: "CCBot", Reason: ReasonRule}, ErrRobotsDisallowed, `disallows agent "CCBot"`},
		{"robots unavailable", &RobotsDisallowedError{URL: "http://a/b", Reason: ReasonUnavailable, Cause: errors.New("boom")}, ErrRobotsDisallowed, "failing closed"},
		{"bad status", &BadStatusError{StatusCode: 500, URL: "http://a", Attempts: 2, Snippet: "oops"}, ErrBadStatus, "HTTP 500 Internal Server Error after 2 attempt(s): oops"},
		{"rate limited", &RateLimitedError{URL: "http://a", Attempts: 3, RetryAfter: time.Minute}, ErrRateLimited, "(Retry-After 1m0s)"},
		{"too large known", &TooLargeError{URL: "http://a", Limit: 10, ContentLength: 99}, ErrTooLarge, "99 bytes exceeds cap of 10"},
		{"too large unknown", &TooLargeError{URL: "http://a", Limit: 10, ContentLength: -1}, ErrTooLarge, "body exceeds cap of 10"},
		{"cross host", &RedirectError{From: "http://a", To: "http://b", Kind: ErrCrossHostRedirect}, ErrCrossHostRedirect, "refusing cross-host redirect"},
		{"too many redirects", &RedirectError{From: "http://a", Hops: 5, Kind: ErrTooManyRedirects}, ErrTooManyRedirects, "exceeded 5 redirects"},
		{"transport", &TransportError{URL: "http://a", Attempts: 4, Cause: errors.New("reset")}, ErrTransport, "transport failure after 4 attempt(s): reset"},
		{"invalid request", &InvalidRequestError{URL: "x", Detail: "bad"}, ErrInvalidRequest, `invalid request "x": bad`},
		{"invalid request no url", &InvalidRequestError{Detail: "empty URL"}, ErrInvalidRequest, "invalid request: empty URL"},
		{"polite wait", &PoliteWaitError{URL: "http://a", Host: "a", Wait: time.Minute, Budget: time.Second}, ErrPoliteWaitExceeded, "requires a 1m0s wait"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if !errors.Is(tc.err, tc.sentinel) {
				t.Errorf("errors.Is(%v, %v) = false", tc.err, tc.sentinel)
			}
			if msg := tc.err.Error(); !bytes.Contains([]byte(msg), []byte(tc.contains)) {
				t.Errorf("Error() = %q, want it to contain %q", msg, tc.contains)
			}
			// No typed error should match an unrelated sentinel.
			if errors.Is(tc.err, errors.New("unrelated")) {
				t.Error("matched an unrelated error")
			}
		})
	}
}
