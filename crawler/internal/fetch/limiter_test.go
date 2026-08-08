package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// These tests use the injected fake clock and recording sleeper. Nothing here
// waits on wall-clock time; the assertions are on the durations the client
// asked to sleep, which is what "polite" actually means in this package.

func TestClient_rate_limiter_delays_repeat_requests_to_one_host(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	c, deps := newTestClient(t, func(cfg *Config) {
		cfg.Transport = hostRouterTransport(srv)
		cfg.DefaultRate = HostRate{RequestsPerSecond: 1, Burst: 1}
		cfg.MaxElapsed = time.Hour
	})

	for i := 0; i < 3; i++ {
		if _, err := c.Do(context.Background(), newReq("http://one.example/x")); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}

	got := deps.sleeps.nonZero()
	if len(got) != 2 {
		t.Fatalf("rate-limit sleeps = %v, want 2 (the first request is free, the next two wait)", got)
	}
	for i, d := range got {
		if d != time.Second {
			t.Errorf("sleep[%d] = %v, want 1s at 1 rps", i, d)
		}
	}
}

func TestClient_rate_limiter_hosts_do_not_block_each_other(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	c, deps := newTestClient(t, func(cfg *Config) {
		cfg.Transport = hostRouterTransport(srv)
		cfg.DefaultRate = HostRate{RequestsPerSecond: 1, Burst: 1}
		cfg.MaxElapsed = time.Hour
	})

	for _, host := range []string{"a.example", "b.example", "c.example", "d.example"} {
		if _, err := c.Do(context.Background(), newReq("http://"+host+"/x")); err != nil {
			t.Fatalf("%s: %v", host, err)
		}
	}
	if got := deps.sleeps.nonZero(); len(got) != 0 {
		t.Errorf("sleeps = %v, want none: each host has its own bucket", got)
	}

	// A second request to the first host does wait, proving the bucket is real.
	if _, err := c.Do(context.Background(), newReq("http://a.example/y")); err != nil {
		t.Fatalf("second a.example request: %v", err)
	}
	if got := deps.sleeps.nonZero(); len(got) != 1 || got[0] != time.Second {
		t.Errorf("sleeps = %v, want exactly one 1s wait", got)
	}
}

func TestClient_rate_limiter_honours_per_host_overrides(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	c, deps := newTestClient(t, func(cfg *Config) {
		cfg.Transport = hostRouterTransport(srv)
		cfg.DefaultRate = HostRate{RequestsPerSecond: 1, Burst: 1}
		cfg.HostRates = map[string]HostRate{
			"fast.example": {RequestsPerSecond: 10, Burst: 10},
		}
		cfg.MaxElapsed = time.Hour
	})

	for i := 0; i < 5; i++ {
		if _, err := c.Do(context.Background(), newReq("http://fast.example/x")); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if got := deps.sleeps.nonZero(); len(got) != 0 {
		t.Errorf("sleeps = %v, want none: burst 10 covers 5 requests", got)
	}
	if got := c.limiters.get("fast.example").effectiveRPS(); got != 10 {
		t.Errorf("effective rate = %v, want 10", got)
	}
	if got := c.limiters.get("other.example").effectiveRPS(); got != 1 {
		t.Errorf("unlisted host rate = %v, want the default 1", got)
	}
}

func TestClient_rate_limiter_config_map_is_copied(t *testing.T) {
	t.Parallel()
	rates := map[string]HostRate{"h.example": {RequestsPerSecond: 7, Burst: 1}}
	c := New(Config{HostRates: rates})
	rates["h.example"] = HostRate{RequestsPerSecond: 999, Burst: 1}
	if got := c.limiters.get("h.example").effectiveRPS(); got != 7 {
		t.Errorf("effective rate = %v, want 7: Config maps must be copied at construction", got)
	}
}

func TestClient_rate_limiter_wait_beyond_budget_returns_ErrPoliteWaitExceeded(t *testing.T) {
	t.Parallel()
	hits := newCounter()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.inc("all")
	}))
	defer srv.Close()

	c, _ := newTestClient(t, func(cfg *Config) {
		cfg.Transport = hostRouterTransport(srv)
		cfg.DefaultRate = HostRate{RequestsPerSecond: 0.1, Burst: 1} // one per 10s
		cfg.MaxElapsed = 2 * time.Second
	})

	if _, err := c.Do(context.Background(), newReq("http://slow.example/x")); err != nil {
		t.Fatalf("first request: %v", err)
	}
	_, err := c.Do(context.Background(), newReq("http://slow.example/y"))
	if !errors.Is(err, ErrPoliteWaitExceeded) {
		t.Fatalf("err = %v, want ErrPoliteWaitExceeded", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Error("PoliteWaitError should also satisfy context.DeadlineExceeded")
	}
	var pw *PoliteWaitError
	if !errors.As(err, &pw) {
		t.Fatalf("errors.As(*PoliteWaitError) failed for %v", err)
	}
	if pw.Host != "slow.example" {
		t.Errorf("Host = %q", pw.Host)
	}
	if pw.Wait <= pw.Budget {
		t.Errorf("Wait %v should exceed Budget %v", pw.Wait, pw.Budget)
	}
	if hits.total() != 1 {
		t.Errorf("server hit %d times, want 1: the second request must never go out", hits.total())
	}
}

func TestClient_rate_limiter_cancellation_during_wait_is_prompt(t *testing.T) {
	t.Parallel()
	hits := newCounter()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.inc("all")
	}))
	defer srv.Close()

	c, deps := newTestClient(t, func(cfg *Config) {
		cfg.Transport = hostRouterTransport(srv)
		cfg.DefaultRate = HostRate{RequestsPerSecond: 1, Burst: 1}
		cfg.MaxElapsed = time.Hour
	})
	if _, err := c.Do(context.Background(), newReq("http://cancel.example/x")); err != nil {
		t.Fatalf("first request: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deps.sleeps.hook = func(int, time.Duration) { cancel() }

	if _, err := c.Do(ctx, newReq("http://cancel.example/y")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if hits.total() != 1 {
		t.Errorf("server hit %d times, want 1", hits.total())
	}
}

func TestHostKey_ignores_port_and_case(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"http://Example.COM/a", "example.com"},
		{"https://example.com:8443/a", "example.com"},
		{"http://example.com:80/a", "example.com"},
		{"http://[::1]:9000/a", "::1"},
	}
	for _, tc := range tests {
		u, err := parseTarget(tc.in)
		if err != nil {
			t.Fatalf("parseTarget(%q): %v", tc.in, err)
		}
		if got := hostKey(u); got != tc.want {
			t.Errorf("hostKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestClient_concurrent_use_is_race_free(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			_, _ = w.Write([]byte("User-agent: *\nCrawl-delay: 1\nDisallow: /blocked/\n"))
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	state := newFakeState()
	c, _ := newTestClient(t, func(cfg *Config) {
		cfg.DisableRobots = false
		cfg.Transport = hostRouterTransport(srv)
		cfg.State = state
		cfg.DefaultRate = HostRate{RequestsPerSecond: 1000, Burst: 1000}
		cfg.MaxElapsed = time.Hour
	})

	hosts := []string{"h1.example", "h2.example", "h3.example"}
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			host := hosts[i%len(hosts)]
			req := newReq("http://" + host + "/data")
			req.ConditionalKey = host
			if _, err := c.Do(context.Background(), req); err != nil {
				t.Errorf("Do: %v", err)
			}
			blocked := newReq("http://" + host + "/blocked/x")
			if _, err := c.Do(context.Background(), blocked); !errors.Is(err, ErrRobotsDisallowed) {
				t.Errorf("blocked path err = %v, want ErrRobotsDisallowed", err)
			}
		}(i)
	}
	wg.Wait()
}
