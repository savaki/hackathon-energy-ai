// Package clock provides implementations of core.Clock: a real wall-clock for
// production and a controllable fake for tests.
//
// Time is injected rather than read from the package-level time functions so
// that visibility timeouts, TTL expiry and backoff can be exercised in tests
// without sleeping. A test that sleeps on wall time is both slow and flaky; a
// test that advances a fake clock is neither.
package clock

import (
	"sync"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// realClock reads the operating-system wall clock.
type realClock struct{}

// Real returns a core.Clock backed by the operating-system wall clock. It is
// stateless and safe for concurrent use.
//
//	deps.Clock = clock.Real()
func Real() core.Clock { return realClock{} }

// Now returns the current wall-clock time.
func (realClock) Now() time.Time { return time.Now() }

// Since returns the time elapsed since t.
func (realClock) Since(t time.Time) time.Duration { return time.Since(t) }

// Fake is a controllable core.Clock for tests. Time only moves when the test
// moves it, which makes timeout behaviour deterministic. All methods are safe
// for concurrent use.
//
//	c := clock.NewFake(time.Unix(0, 0).UTC())
//	q.Receive(ctx, 1)      // leases a message for 30s
//	c.Advance(31 * time.Second)
//	q.Receive(ctx, 1)      // the lease has expired; the message is visible again
type Fake struct {
	mu  sync.RWMutex
	now time.Time
}

// NewFake returns a Fake clock positioned at t. Callers should pass an explicit
// instant (typically a fixed UTC time) so that failures are reproducible.
func NewFake(t time.Time) *Fake { return &Fake{now: t} }

// Now returns the fake clock's current instant.
func (f *Fake) Now() time.Time {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.now
}

// Since returns the duration between t and the fake clock's current instant.
// It is negative when t is in the fake clock's future.
func (f *Fake) Since(t time.Time) time.Duration { return f.Now().Sub(t) }

// Advance moves the fake clock forward by d and returns the new instant. A
// negative d moves it backwards, which is occasionally useful for testing
// clock-skew handling.
func (f *Fake) Advance(d time.Duration) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
	return f.now
}

// Set positions the fake clock at exactly t.
func (f *Fake) Set(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = t
}

// Compile-time proof that both implementations satisfy the contract.
var (
	_ core.Clock = realClock{}
	_ core.Clock = (*Fake)(nil)
)
