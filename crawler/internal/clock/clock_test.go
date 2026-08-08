package clock_test

import (
	"sync"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/clock"
)

var epoch = time.Date(2024, time.March, 1, 12, 0, 0, 0, time.UTC)

func TestReal_Now_movesForwardAndSinceIsNonNegative(t *testing.T) {
	t.Parallel()

	c := clock.Real()
	start := c.Now()
	if start.IsZero() {
		t.Fatal("Real().Now() returned the zero time")
	}
	if d := c.Since(start); d < 0 {
		t.Fatalf("Since(start) = %v, want >= 0", d)
	}
}

func TestFake_Now_doesNotAdvanceOnItsOwn(t *testing.T) {
	t.Parallel()

	c := clock.NewFake(epoch)
	first := c.Now()
	second := c.Now()
	if !first.Equal(epoch) || !second.Equal(epoch) {
		t.Fatalf("Now() = %v then %v, want %v both times", first, second, epoch)
	}
}

func TestFake_AdvanceAndSet(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		ops  func(*clock.Fake)
		want time.Time
	}{
		{
			name: "advance forward",
			ops:  func(c *clock.Fake) { c.Advance(90 * time.Second) },
			want: epoch.Add(90 * time.Second),
		},
		{
			name: "advance accumulates",
			ops: func(c *clock.Fake) {
				c.Advance(time.Minute)
				c.Advance(2 * time.Minute)
			},
			want: epoch.Add(3 * time.Minute),
		},
		{
			name: "advance backwards models clock skew",
			ops:  func(c *clock.Fake) { c.Advance(-time.Hour) },
			want: epoch.Add(-time.Hour),
		},
		{
			name: "set jumps to an absolute instant",
			ops: func(c *clock.Fake) {
				c.Advance(time.Hour)
				c.Set(epoch.AddDate(0, 0, 1))
			},
			want: epoch.AddDate(0, 0, 1),
		},
		{
			name: "zero advance is a no-op",
			ops:  func(c *clock.Fake) { c.Advance(0) },
			want: epoch,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := clock.NewFake(epoch)
			tc.ops(c)
			if got := c.Now(); !got.Equal(tc.want) {
				t.Fatalf("Now() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFake_Advance_returnsNewInstant(t *testing.T) {
	t.Parallel()

	c := clock.NewFake(epoch)
	got := c.Advance(5 * time.Second)
	if want := epoch.Add(5 * time.Second); !got.Equal(want) {
		t.Fatalf("Advance() = %v, want %v", got, want)
	}
}

func TestFake_Since(t *testing.T) {
	t.Parallel()

	c := clock.NewFake(epoch)
	c.Advance(10 * time.Second)

	if got, want := c.Since(epoch), 10*time.Second; got != want {
		t.Fatalf("Since(epoch) = %v, want %v", got, want)
	}
	if got, want := c.Since(epoch.Add(time.Minute)), -50*time.Second; got != want {
		t.Fatalf("Since(future) = %v, want %v", got, want)
	}
}

// The queue leases messages from many goroutines while a test advances time;
// the fake must not race. Run with -race for this to mean anything.
func TestFake_concurrentReadsAndAdvances_areRaceFree(t *testing.T) {
	t.Parallel()

	c := clock.NewFake(epoch)
	const writers, readers, steps = 4, 8, 100

	var wg sync.WaitGroup
	wg.Add(writers + readers)
	for range writers {
		go func() {
			defer wg.Done()
			for range steps {
				c.Advance(time.Millisecond)
			}
		}()
	}
	for range readers {
		go func() {
			defer wg.Done()
			for range steps {
				_ = c.Since(c.Now())
			}
		}()
	}
	wg.Wait()

	want := epoch.Add(writers * steps * time.Millisecond)
	if got := c.Now(); !got.Equal(want) {
		t.Fatalf("after concurrent advances Now() = %v, want %v", got, want)
	}
}
