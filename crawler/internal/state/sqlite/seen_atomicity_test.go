package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// This file guards the guard.
//
// TestSeen_concurrentCallersElectExactlyOneWinner (in sqlite_test.go) is only
// meaningful if it can actually detect a non-atomic Seen. naiveSeen is the
// read-then-write implementation this package deliberately does not use; the
// test below runs the same race against it and fails if it survives. Without
// this, a future refactor could quietly make the concurrency test vacuous —
// for instance by serialising every call — and nobody would notice until two
// Lambdas duplicated a day of records.
//
// naiveSeen is defined in a _test.go file, so it never reaches a build.
func (s *Store) naiveSeen(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	now := s.clk.Now().UnixNano()

	var expires int64
	err := s.db.QueryRowContext(ctx, `SELECT expires_at FROM seen WHERE key = ?`, key).Scan(&expires)
	if err == nil && expires > now {
		return true, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}

	_, err = s.db.ExecContext(ctx, `
INSERT INTO seen (key, first_seen_at, expires_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET expires_at = excluded.expires_at`,
		key, now, s.clk.Now().Add(ttl).UnixNano())
	return false, err
}

func TestSeen_theConcurrencyTestCatchesANonAtomicImplementation(t *testing.T) {
	t.Parallel()

	// A naive implementation could in principle get lucky once. Three
	// independent rounds makes a spurious pass vanishingly unlikely without
	// making the test depend on timing.
	const rounds = 3
	best := int64(1)

	for round := range rounds {
		s, err := Open(Options{Path: filepath.Join(t.TempDir(), "naive.db")})
		if err != nil {
			t.Fatalf("Open = %v", err)
		}

		claims := raceForOneKey(t, func(ctx context.Context) (bool, error) {
			return s.naiveSeen(ctx, "contended", time.Hour)
		})
		if err := s.Close(); err != nil {
			t.Fatalf("Close = %v", err)
		}

		t.Logf("round %d: the non-atomic implementation handed out %d claims (correct answer: 1)", round, claims)
		if claims > best {
			best = claims
		}
	}

	if best <= 1 {
		t.Fatal("a read-then-write Seen was not caught by the concurrent race; the atomicity test no longer has teeth")
	}
}

// raceForOneKey releases many goroutines onto seen simultaneously and returns
// how many were told they were the first to claim the key.
func raceForOneKey(t *testing.T, seen func(context.Context) (bool, error)) int64 {
	t.Helper()

	const goroutines = 64
	var (
		claimed atomic.Int64
		start   = make(chan struct{})
		wg      sync.WaitGroup
	)
	errs := make(chan error, goroutines)

	wg.Add(goroutines)
	for range goroutines {
		go func() {
			defer wg.Done()
			<-start
			ok, err := seen(t.Context())
			if err != nil {
				errs <- err
				return
			}
			if !ok {
				claimed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("seen = %v", err)
	}
	return claimed.Load()
}

// The atomic implementation must survive the very race that breaks the naive
// one, run through the same harness so the comparison is exact.
func TestSeen_atomicImplementationSurvivesTheSameRace(t *testing.T) {
	t.Parallel()

	s, err := Open(Options{Path: filepath.Join(t.TempDir(), "atomic.db")})
	if err != nil {
		t.Fatalf("Open = %v", err)
	}
	defer s.Close()

	if got := raceForOneKey(t, func(ctx context.Context) (bool, error) {
		return s.Seen(ctx, "contended", time.Hour)
	}); got != 1 {
		t.Fatalf("Seen handed out %d claims, want exactly 1", got)
	}
}
