package fetch

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// ---------------------------------------------------------------------------
// Fake clock
// ---------------------------------------------------------------------------

// fakeClock is a virtual clock. Nothing in these tests ever waits on wall-clock
// time: every sleep the client performs advances this clock instead.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Since(t time.Time) time.Duration { return c.Now().Sub(t) }

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// ---------------------------------------------------------------------------
// Recording sleeper
// ---------------------------------------------------------------------------

// sleepRecorder replaces the client's sleep. It records the requested duration,
// advances the virtual clock and returns immediately, so retry and rate-limit
// behaviour is observable without any real delay.
type sleepRecorder struct {
	clock *fakeClock

	mu    sync.Mutex
	calls []time.Duration
	// hook runs before each recorded sleep, letting a test cancel a context
	// mid-backoff.
	hook func(n int, d time.Duration)
}

func (s *sleepRecorder) sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.calls = append(s.calls, d)
	n := len(s.calls)
	hook := s.hook
	s.mu.Unlock()

	if hook != nil {
		hook(n, d)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.clock.advance(d)
	return nil
}

func (s *sleepRecorder) durations() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.calls...)
}

// nonZero returns only the sleeps that actually asked for a delay.
func (s *sleepRecorder) nonZero() []time.Duration {
	var out []time.Duration
	for _, d := range s.durations() {
		if d > 0 {
			out = append(out, d)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Fake StateStore
// ---------------------------------------------------------------------------

// fakeState is an in-memory core.StateStore. It is defined here rather than
// imported so this package's tests do not depend on another package's progress.
type fakeState struct {
	mu         sync.Mutex
	validators map[string]core.Validator
	seen       map[string]bool
	checks     map[string][]byte

	getErr error
	putErr error
	gets   int
	puts   int
}

func newFakeState() *fakeState {
	return &fakeState{
		validators: make(map[string]core.Validator),
		seen:       make(map[string]bool),
		checks:     make(map[string][]byte),
	}
}

func (s *fakeState) GetValidator(_ context.Context, key string) (core.Validator, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets++
	if s.getErr != nil {
		return core.Validator{}, false, s.getErr
	}
	v, ok := s.validators[key]
	return v, ok, nil
}

func (s *fakeState) PutValidator(_ context.Context, key string, v core.Validator) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts++
	if s.putErr != nil {
		return s.putErr
	}
	s.validators[key] = v
	return nil
}

func (s *fakeState) Seen(_ context.Context, key string, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.seen[key]
	s.seen[key] = true
	return was, nil
}

func (s *fakeState) Unsee(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.seen, key)
	return nil
}

func (s *fakeState) GetCheckpoint(_ context.Context, source string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checks[source], nil
}

func (s *fakeState) PutCheckpoint(_ context.Context, source string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checks[source] = data
	return nil
}

func (s *fakeState) validator(key string) (core.Validator, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.validators[key]
	return v, ok
}

func (s *fakeState) putCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.puts
}

// ---------------------------------------------------------------------------
// Test client construction
// ---------------------------------------------------------------------------

// testDeps bundles the deterministic seams a test needs to inspect.
type testDeps struct {
	clock  *fakeClock
	sleeps *sleepRecorder
}

// newTestClient builds a Client whose time, sleeping and jitter are fully
// deterministic. Callers get the seams back so they can assert on delays.
//
// Defaults chosen for tests: robots enforcement off (the robots tests turn it
// back on), a fast rate limit so unrelated tests are not perturbed by
// politeness delays, and identity jitter so backoff values are exact.
func newTestClient(t *testing.T, mutate func(*Config)) (*Client, *testDeps) {
	t.Helper()
	clock := newFakeClock()
	sleeps := &sleepRecorder{clock: clock}

	cfg := Config{
		UserAgent:     "TestCrawler/1.0 (contact: test@example.invalid)",
		Clock:         clock,
		DisableRobots: true,
		DefaultRate:   HostRate{RequestsPerSecond: 1000, Burst: 1000},
		sleep:         sleeps.sleep,
		jitter:        func(d time.Duration) time.Duration { return d }, // no randomness
	}
	if mutate != nil {
		mutate(&cfg)
	}
	return New(cfg), &testDeps{clock: clock, sleeps: sleeps}
}

// newReq is shorthand for a plain GET core.Request.
func newReq(u string) core.Request { return core.Request{URL: u} }

// hostRouterTransport sends every request to a single test server regardless of
// the hostname in the URL, so tests can use distinct fake hostnames and
// exercise per-host behaviour without DNS.
func hostRouterTransport(srv *httptest.Server) http.RoundTripper {
	addr := srv.Listener.Addr().String()
	return &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
		DisableKeepAlives: true,
	}
}

// counter is a race-safe request counter for test handlers.
type counter struct {
	mu sync.Mutex
	n  int
	by map[string]int
}

func newCounter() *counter { return &counter{by: make(map[string]int)} }

func (c *counter) inc(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	c.by[key]++
	return c.n
}

func (c *counter) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

func (c *counter) get(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.by[key]
}
