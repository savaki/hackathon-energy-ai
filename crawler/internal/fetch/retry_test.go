package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClient_Do_retries_5xx_then_succeeds(t *testing.T) {
	t.Parallel()
	hits := newCounter()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.inc("all") < 3 {
			http.Error(w, "upstream wobbling", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("finally"))
	}))
	defer srv.Close()

	c, deps := newTestClient(t, func(cfg *Config) {
		cfg.MaxAttempts = 4
		cfg.BaseBackoff = 100 * time.Millisecond
	})
	resp, err := c.Do(context.Background(), newReq(srv.URL))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if string(resp.Body) != "finally" {
		t.Errorf("Body = %q", resp.Body)
	}
	if hits.total() != 3 {
		t.Errorf("server hit %d times, want 3", hits.total())
	}
	// Identity jitter means backoff is exactly base, then base*2.
	want := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond}
	got := deps.sleeps.nonZero()
	if len(got) != len(want) {
		t.Fatalf("backoff sleeps = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("backoff[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestClient_Do_retry_exhaustion_returns_ErrBadStatus(t *testing.T) {
	t.Parallel()
	hits := newCounter()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.inc("all")
		http.Error(w, "database is on fire", http.StatusInternalServerError)
	}))
	defer srv.Close()

	c, _ := newTestClient(t, func(cfg *Config) { cfg.MaxAttempts = 3 })
	resp, err := c.Do(context.Background(), newReq(srv.URL))
	if !errors.Is(err, ErrBadStatus) {
		t.Fatalf("err = %v, want ErrBadStatus", err)
	}
	var bad *BadStatusError
	if !errors.As(err, &bad) {
		t.Fatalf("errors.As(*BadStatusError) failed for %v", err)
	}
	if bad.StatusCode != http.StatusInternalServerError {
		t.Errorf("StatusCode = %d, want 500", bad.StatusCode)
	}
	if bad.Attempts != 3 {
		t.Errorf("Attempts = %d, want 3", bad.Attempts)
	}
	if !strings.Contains(bad.Snippet, "database is on fire") {
		t.Errorf("Snippet = %q, want the origin's message", bad.Snippet)
	}
	if hits.total() != 3 {
		t.Errorf("server hit %d times, want MaxAttempts=3", hits.total())
	}
	// The response is still handed back so callers can inspect the error page.
	if resp == nil || !strings.Contains(string(resp.Body), "database is on fire") {
		t.Error("expected the error response body to be returned alongside the error")
	}
}

func TestClient_Do_429_exhaustion_returns_ErrRateLimited(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("slow down"))
	}))
	defer srv.Close()

	c, _ := newTestClient(t, func(cfg *Config) { cfg.MaxAttempts = 2 })
	_, err := c.Do(context.Background(), newReq(srv.URL))
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	if !errors.Is(err, ErrBadStatus) {
		t.Error("a 429 should also match ErrBadStatus")
	}
	var rl *RateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("errors.As(*RateLimitedError) failed for %v", err)
	}
	if rl.Attempts != 2 {
		t.Errorf("Attempts = %d, want 2", rl.Attempts)
	}
	if rl.RetryAfter != time.Second {
		t.Errorf("RetryAfter = %v, want 1s", rl.RetryAfter)
	}
}

func TestClient_Do_honours_retry_after_in_both_formats(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()

	tests := []struct {
		name      string
		header    func() string
		wantSleep time.Duration
	}{
		{
			name:      "delta seconds",
			header:    func() string { return "7" },
			wantSleep: 7 * time.Second,
		},
		{
			name:      "http date in the future",
			header:    func() string { return clock.Now().Add(45 * time.Second).UTC().Format(http.TimeFormat) },
			wantSleep: 45 * time.Second,
		},
		{
			name:      "http date in the past clamps to zero",
			header:    func() string { return clock.Now().Add(-time.Hour).UTC().Format(http.TimeFormat) },
			wantSleep: 0,
		},
		{
			name:      "unparseable falls back to backoff",
			header:    func() string { return "next tuesday" },
			wantSleep: 250 * time.Millisecond,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hits := newCounter()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hits.inc("all") == 1 {
					w.Header().Set("Retry-After", tc.header())
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte("ok"))
			}))
			defer srv.Close()

			c, deps := newTestClient(t, func(cfg *Config) {
				cfg.Clock = clock
				cfg.MaxAttempts = 2
				cfg.BaseBackoff = 250 * time.Millisecond
				cfg.MaxElapsed = time.Hour
			})
			// Share the clock the header was computed against.
			deps.sleeps.clock = clock

			if _, err := c.Do(context.Background(), newReq(srv.URL)); err != nil {
				t.Fatalf("Do: %v", err)
			}
			got := deps.sleeps.durations()
			if len(got) == 0 {
				t.Fatalf("no sleep recorded; the retry should have waited")
			}
			last := got[len(got)-1]
			if last != tc.wantSleep {
				t.Errorf("retry wait = %v, want %v (recorded: %v)", last, tc.wantSleep, got)
			}
		})
	}
}

func TestClient_Do_retry_after_beyond_cap_is_not_retried(t *testing.T) {
	t.Parallel()
	hits := newCounter()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.inc("all")
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	c, deps := newTestClient(t, func(cfg *Config) {
		cfg.MaxAttempts = 5
		cfg.MaxRetryAfter = 30 * time.Second
		cfg.MaxElapsed = time.Hour
	})
	_, err := c.Do(context.Background(), newReq(srv.URL))
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	if hits.total() != 1 {
		t.Errorf("server hit %d times, want 1: an hour-long Retry-After must not be waited out", hits.total())
	}
	if len(deps.sleeps.nonZero()) != 0 {
		t.Errorf("unexpected sleeps %v", deps.sleeps.nonZero())
	}
}

func TestClient_Do_stops_retrying_when_elapsed_budget_is_exhausted(t *testing.T) {
	t.Parallel()
	hits := newCounter()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.inc("all")
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	c, _ := newTestClient(t, func(cfg *Config) {
		cfg.MaxAttempts = 10
		cfg.BaseBackoff = 2 * time.Second
		cfg.MaxElapsed = 3 * time.Second // room for one backoff, not two
	})
	_, err := c.Do(context.Background(), newReq(srv.URL))
	if !errors.Is(err, ErrBadStatus) {
		t.Fatalf("err = %v, want ErrBadStatus", err)
	}
	if hits.total() >= 10 {
		t.Errorf("server hit %d times; MaxElapsed should have stopped retries well before MaxAttempts", hits.total())
	}
}

func TestClient_Do_does_not_retry_4xx_other_than_429(t *testing.T) {
	t.Parallel()
	for _, status := range []int{
		http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			hits := newCounter()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.inc("all")
				w.WriteHeader(status)
			}))
			defer srv.Close()

			c, _ := newTestClient(t, func(cfg *Config) { cfg.MaxAttempts = 5 })
			_, err := c.Do(context.Background(), newReq(srv.URL))
			if !errors.Is(err, ErrBadStatus) {
				t.Fatalf("err = %v, want ErrBadStatus", err)
			}
			if errors.Is(err, ErrRateLimited) {
				t.Error("a non-429 4xx must not be reported as ErrRateLimited")
			}
			if hits.total() != 1 {
				t.Errorf("server hit %d times, want exactly 1: 4xx is not retryable", hits.total())
			}
		})
	}
}

func TestClient_Do_context_cancellation_mid_retry_aborts_promptly(t *testing.T) {
	t.Parallel()
	hits := newCounter()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.inc("all")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c, deps := newTestClient(t, func(cfg *Config) {
		cfg.MaxAttempts = 10
		cfg.BaseBackoff = time.Second
		cfg.MaxElapsed = time.Hour
	})
	// Cancel while the client is in its first backoff.
	deps.sleeps.hook = func(n int, _ time.Duration) {
		if n == 1 {
			cancel()
		}
	}

	_, err := c.Do(ctx, newReq(srv.URL))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if hits.total() != 1 {
		t.Errorf("server hit %d times, want 1: cancellation must stop the retry loop", hits.total())
	}
}

func TestClient_Do_context_already_cancelled_makes_no_request(t *testing.T) {
	t.Parallel()
	hits := newCounter()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.inc("all")
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	c, _ := newTestClient(t, nil)
	if _, err := c.Do(ctx, newReq(srv.URL)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if hits.total() != 0 {
		t.Errorf("server hit %d times, want 0", hits.total())
	}
}

func TestClient_Do_transport_failure_is_retried_then_reported(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	addr := srv.URL
	srv.Close() // nothing is listening now

	c, deps := newTestClient(t, func(cfg *Config) {
		cfg.MaxAttempts = 3
		cfg.BaseBackoff = 10 * time.Millisecond
		cfg.MaxElapsed = time.Hour
	})
	_, err := c.Do(context.Background(), newReq(addr))
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("err = %v, want ErrTransport", err)
	}
	var te *TransportError
	if !errors.As(err, &te) {
		t.Fatalf("errors.As(*TransportError) failed for %v", err)
	}
	if te.Attempts != 3 {
		t.Errorf("Attempts = %d, want 3", te.Attempts)
	}
	if te.Unwrap() == nil {
		t.Error("TransportError must expose the underlying cause")
	}
	if n := len(deps.sleeps.nonZero()); n != 2 {
		t.Errorf("backoff sleeps = %d, want 2 between 3 attempts", n)
	}
}

func TestParseRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		in     string
		want   time.Duration
		wantOK bool
	}{
		{"empty", "", 0, false},
		{"whitespace", "   ", 0, false},
		{"zero seconds", "0", 0, true},
		{"delta seconds", "120", 2 * time.Minute, true},
		{"negative seconds clamp to zero", "-5", 0, true},
		{"http date future", now.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second, true},
		{"http date past", now.Add(-90 * time.Second).Format(http.TimeFormat), 0, true},
		{"rfc850 date", now.Add(time.Minute).Format(time.RFC850), time.Minute, true},
		{"garbage", "soon", 0, false},
		{"float seconds are not valid", "1.5", 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseRetryAfter(tc.in, now)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if got != tc.want {
				t.Errorf("duration = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClient_backoff_grows_exponentially_and_is_capped(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(t, func(cfg *Config) {
		cfg.BaseBackoff = time.Second
		cfg.MaxBackoff = 8 * time.Second
	})
	want := []time.Duration{
		1 * time.Second, 2 * time.Second, 4 * time.Second,
		8 * time.Second, 8 * time.Second, 8 * time.Second,
	}
	for i, w := range want {
		if got := c.backoff(i + 1); got != w {
			t.Errorf("backoff(%d) = %v, want %v", i+1, got, w)
		}
	}
}

func TestFullJitter_stays_within_bounds(t *testing.T) {
	t.Parallel()
	if got := fullJitter(0); got != 0 {
		t.Errorf("fullJitter(0) = %v, want 0", got)
	}
	if got := fullJitter(-time.Second); got != 0 {
		t.Errorf("fullJitter(negative) = %v, want 0", got)
	}
	const d = time.Second
	sawBelow := false
	for i := 0; i < 200; i++ {
		got := fullJitter(d)
		if got < 0 || got > d {
			t.Fatalf("fullJitter(%v) = %v, out of [0,%v]", d, got, d)
		}
		if got < d/2 {
			sawBelow = true
		}
	}
	if !sawBelow {
		t.Error("full jitter never produced a value below half the cap; distribution looks wrong")
	}
}
