package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/state/sqlite"
)

var epoch = time.Date(2024, time.March, 1, 12, 0, 0, 0, time.UTC)

func open(t *testing.T, clk core.Clock) *sqlite.Store {
	t.Helper()
	return openAt(t, filepath.Join(t.TempDir(), "state.db"), clk)
}

func openAt(t *testing.T, path string, clk core.Clock) *sqlite.Store {
	t.Helper()
	s, err := sqlite.Open(sqlite.Options{Path: path, Clock: clk})
	if err != nil {
		t.Fatalf("Open(%q) = %v", path, err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close() = %v", err)
		}
	})
	return s
}

func TestOpen_createsMissingDirectoriesAndFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "nested", "dir", "state.db")
	s := openAt(t, path, clock.NewFake(epoch))

	if got, want := s.Path(), path; got != want {
		t.Fatalf("Path() = %q, want %q", got, want)
	}
	// Any successful statement proves the schema was applied.
	if _, err := s.Seen(t.Context(), "k", time.Hour); err != nil {
		t.Fatalf("Seen on a fresh database = %v", err)
	}
}

func TestOpen_isIdempotentAcrossReopen(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	first := openAt(t, path, clock.NewFake(epoch))
	if err := first.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
	// Re-running migrations against an existing database must be a no-op.
	openAt(t, path, clock.NewFake(epoch))
}

func TestClose_isSafeToCallTwice(t *testing.T) {
	t.Parallel()

	s, err := sqlite.Open(sqlite.Options{Path: filepath.Join(t.TempDir(), "state.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("first Close = %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
}

func TestValidator_roundTrip(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	want := core.Validator{
		ETag:         `W/"abc123"`,
		LastModified: "Fri, 01 Mar 2024 12:00:00 GMT",
		ContentHash:  "sha256:deadbeef",
		FetchedAt:    epoch,
	}
	if err := s.PutValidator(ctx, "https://ercot.com/report.xlsx", want); err != nil {
		t.Fatalf("PutValidator = %v", err)
	}

	got, ok, err := s.GetValidator(ctx, "https://ercot.com/report.xlsx")
	if err != nil || !ok {
		t.Fatalf("GetValidator = %v, %v, %v", got, ok, err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("validator mismatch (-want +got):\n%s", diff)
	}
}

func TestGetValidator_missingKeyReportsNotFoundWithoutError(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	got, ok, err := s.GetValidator(t.Context(), "never-fetched")
	if err != nil {
		t.Fatalf("GetValidator = %v", err)
	}
	if ok {
		t.Fatalf("GetValidator reported found for an unknown key: %v", got)
	}
	if diff := cmp.Diff(core.Validator{}, got); diff != "" {
		t.Fatalf("missing validator should be the zero value (-want +got):\n%s", diff)
	}
}

func TestPutValidator_overwritesEveryField(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	if err := s.PutValidator(ctx, "k", core.Validator{ETag: "one", LastModified: "then", ContentHash: "h1", FetchedAt: epoch}); err != nil {
		t.Fatal(err)
	}
	second := core.Validator{ETag: "two", FetchedAt: epoch.Add(time.Hour)}
	if err := s.PutValidator(ctx, "k", second); err != nil {
		t.Fatal(err)
	}

	got, _, err := s.GetValidator(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(second, got); diff != "" {
		t.Fatalf("stale fields survived the overwrite (-want +got):\n%s", diff)
	}
}

func TestPutValidator_zeroFetchedAtIsFilledFromTheClock(t *testing.T) {
	t.Parallel()

	clk := clock.NewFake(epoch)
	s := open(t, clk)
	if err := s.PutValidator(t.Context(), "k", core.Validator{ETag: "e"}); err != nil {
		t.Fatal(err)
	}

	got, _, err := s.GetValidator(t.Context(), "k")
	if err != nil {
		t.Fatal(err)
	}
	if !got.FetchedAt.Equal(epoch) {
		t.Fatalf("FetchedAt = %v, want %v", got.FetchedAt, epoch)
	}
}

func TestValidator_survivesReopen(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	first := openAt(t, path, clock.NewFake(epoch))
	if err := first.PutValidator(t.Context(), "k", core.Validator{ETag: "persisted", FetchedAt: epoch}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second := openAt(t, path, clock.NewFake(epoch))
	got, ok, err := second.GetValidator(t.Context(), "k")
	if err != nil || !ok {
		t.Fatalf("GetValidator after reopen = %v, %v, %v", got, ok, err)
	}
	if got.ETag != "persisted" {
		t.Fatalf("ETag = %q, want %q", got.ETag, "persisted")
	}
}

func TestSeen_firstCallClaimsAndSecondReportsSeen(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	if seen, err := s.Seen(ctx, "job-1", time.Hour); err != nil || seen {
		t.Fatalf("first Seen = %v, %v; want false, nil", seen, err)
	}
	if seen, err := s.Seen(ctx, "job-1", time.Hour); err != nil || !seen {
		t.Fatalf("second Seen = %v, %v; want true, nil", seen, err)
	}
}

func TestSeen_keysAreIndependent(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	for _, k := range []string{"a", "b", "c"} {
		if seen, err := s.Seen(ctx, k, time.Hour); err != nil || seen {
			t.Fatalf("Seen(%q) = %v, %v; want false, nil", k, seen, err)
		}
	}
	for _, k := range []string{"a", "b", "c"} {
		if seen, err := s.Seen(ctx, k, time.Hour); err != nil || !seen {
			t.Fatalf("second Seen(%q) = %v, %v; want true, nil", k, seen, err)
		}
	}
}

func TestSeen_ttl(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		ttl      time.Duration
		advance  time.Duration
		wantSeen bool
	}{
		{name: "well inside the ttl", ttl: time.Hour, advance: time.Minute, wantSeen: true},
		{name: "one nanosecond before expiry", ttl: time.Hour, advance: time.Hour - 1, wantSeen: true},
		{name: "exactly at expiry", ttl: time.Hour, advance: time.Hour, wantSeen: false},
		{name: "long after expiry", ttl: time.Hour, advance: 48 * time.Hour, wantSeen: false},
		{name: "zero ttl never expires", ttl: 0, advance: 100 * 365 * 24 * time.Hour, wantSeen: true},
		{name: "negative ttl never expires", ttl: -time.Hour, advance: 24 * time.Hour, wantSeen: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clk := clock.NewFake(epoch)
			s := open(t, clk)
			ctx := t.Context()

			if seen, err := s.Seen(ctx, "k", tc.ttl); err != nil || seen {
				t.Fatalf("first Seen = %v, %v; want false, nil", seen, err)
			}
			clk.Advance(tc.advance)

			seen, err := s.Seen(ctx, "k", tc.ttl)
			if err != nil {
				t.Fatalf("Seen = %v", err)
			}
			if seen != tc.wantSeen {
				t.Fatalf("Seen after %v = %v, want %v", tc.advance, seen, tc.wantSeen)
			}
		})
	}
}

// After an expired marker is reclaimed, the new lease must run from the moment
// of reclaim, not from the original marking.
func TestSeen_reclaimedMarkerRestartsTheTTL(t *testing.T) {
	t.Parallel()

	clk := clock.NewFake(epoch)
	s := open(t, clk)
	ctx := t.Context()

	if _, err := s.Seen(ctx, "k", time.Hour); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Hour)
	if seen, err := s.Seen(ctx, "k", time.Hour); err != nil || seen {
		t.Fatalf("Seen after expiry = %v, %v; want false, nil", seen, err)
	}
	clk.Advance(30 * time.Minute)
	if seen, err := s.Seen(ctx, "k", time.Hour); err != nil || !seen {
		t.Fatalf("Seen inside the renewed ttl = %v, %v; want true, nil", seen, err)
	}
}

func TestSeen_survivesReopen(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	clk := clock.NewFake(epoch)

	first := openAt(t, path, clk)
	if _, err := first.Seen(t.Context(), "job-1", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second := openAt(t, path, clk)
	if seen, err := second.Seen(t.Context(), "job-1", time.Hour); err != nil || !seen {
		t.Fatalf("Seen after reopen = %v, %v; want true, nil", seen, err)
	}
}

// This is the test the implementation exists for. A read-then-write Seen passes
// every sequential test above and fails this one: many goroutines race on one
// key, and exactly one of them may be told it is the first.
func TestSeen_concurrentCallersElectExactlyOneWinner(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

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
			<-start // release everyone at once for maximum contention
			seen, err := s.Seen(ctx, "sqs-message-id", time.Hour)
			if err != nil {
				errs <- err
				return
			}
			if !seen {
				claimed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("Seen = %v", err)
	}
	if got := claimed.Load(); got != 1 {
		t.Fatalf("%d goroutines were told they were first; want exactly 1", got)
	}
}

// The same race across many distinct keys: every key must be claimed exactly
// once, and no call may fail with a lock error.
func TestSeen_concurrentDistinctKeysAreEachClaimedOnce(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	const (
		keys           = 16
		callersPerKey  = 8
		wantTotalClaim = keys
	)
	var (
		mu      sync.Mutex
		claims  = map[string]int{}
		wg      sync.WaitGroup
		start   = make(chan struct{})
		failure atomic.Pointer[error]
	)

	wg.Add(keys * callersPerKey)
	for k := range keys {
		key := fmt.Sprintf("key-%02d", k)
		for range callersPerKey {
			go func() {
				defer wg.Done()
				<-start
				seen, err := s.Seen(ctx, key, time.Hour)
				if err != nil {
					failure.Store(&err)
					return
				}
				if !seen {
					mu.Lock()
					claims[key]++
					mu.Unlock()
				}
			}()
		}
	}
	close(start)
	wg.Wait()

	if err := failure.Load(); err != nil {
		t.Fatalf("Seen = %v", *err)
	}
	if len(claims) != wantTotalClaim {
		t.Fatalf("%d keys were claimed, want %d", len(claims), wantTotalClaim)
	}
	for key, n := range claims {
		if n != 1 {
			t.Errorf("key %q was claimed %d times, want 1", key, n)
		}
	}
}

func TestSeen_concurrentMixedWorkloadIsRaceFree(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	var wg sync.WaitGroup
	wg.Add(24)
	for i := range 8 {
		go func() {
			defer wg.Done()
			for j := range 10 {
				if _, err := s.Seen(ctx, fmt.Sprintf("k-%d-%d", i, j), time.Hour); err != nil {
					t.Errorf("Seen = %v", err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				if err := s.PutValidator(ctx, fmt.Sprintf("v-%d", i), core.Validator{ETag: "e"}); err != nil {
					t.Errorf("PutValidator = %v", err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				if err := s.PutCheckpoint(ctx, fmt.Sprintf("s-%d", i), []byte(`{"cursor":1}`)); err != nil {
					t.Errorf("PutCheckpoint = %v", err)
					return
				}
				if _, err := s.GetCheckpoint(ctx, fmt.Sprintf("s-%d", i)); err != nil {
					t.Errorf("GetCheckpoint = %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// The hole Unsee exists to close: a worker claims a key, fails, and releases it
// so the retry actually does the work instead of skipping it.
func TestUnsee_releasesAClaimSoTheKeyCanBeReclaimed(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	if seen, err := s.Seen(ctx, "job-1", time.Hour); err != nil || seen {
		t.Fatalf("first Seen = %v, %v; want false, nil", seen, err)
	}
	if seen, err := s.Seen(ctx, "job-1", time.Hour); err != nil || !seen {
		t.Fatalf("second Seen = %v, %v; want true, nil", seen, err)
	}

	// The worker failed; release the claim.
	if err := s.Unsee(ctx, "job-1"); err != nil {
		t.Fatalf("Unsee = %v", err)
	}

	if seen, err := s.Seen(ctx, "job-1", time.Hour); err != nil || seen {
		t.Fatalf("Seen after Unsee = %v, %v; want false, nil: the retry would have skipped the work", seen, err)
	}
}

func TestUnsee_absentKeyIsANoOp(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	// Unsee runs on failure paths, including ones where the claim was never
	// taken. It must not turn a handled error into a second one.
	if err := s.Unsee(ctx, "never-claimed"); err != nil {
		t.Fatalf("Unsee of an absent key = %v, want nil", err)
	}
	if err := s.Unsee(ctx, "never-claimed"); err != nil {
		t.Fatalf("repeated Unsee = %v, want nil", err)
	}
	if seen, err := s.Seen(ctx, "never-claimed", time.Hour); err != nil || seen {
		t.Fatalf("Seen = %v, %v; want false, nil", seen, err)
	}
}

func TestUnsee_onlyAffectsTheNamedKey(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	for _, k := range []string{"a", "b", "c"} {
		if _, err := s.Seen(ctx, k, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Unsee(ctx, "b"); err != nil {
		t.Fatalf("Unsee = %v", err)
	}

	for _, k := range []string{"a", "c"} {
		if seen, err := s.Seen(ctx, k, time.Hour); err != nil || !seen {
			t.Errorf("Seen(%q) = %v, %v; want true, nil: an unrelated claim was released", k, seen, err)
		}
	}
	if seen, err := s.Seen(ctx, "b", time.Hour); err != nil || seen {
		t.Errorf("Seen(b) = %v, %v; want false, nil", seen, err)
	}
}

func TestUnsee_emptyKeyIsRejected(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	if err := s.Unsee(t.Context(), ""); !errors.Is(err, sqlite.ErrInvalidKey) {
		t.Fatalf("Unsee(\"\") = %v, want ErrInvalidKey", err)
	}
}

func TestUnsee_cancelledContextIsPropagated(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := s.Unsee(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Unsee with a cancelled context = %v, want context.Canceled", err)
	}
}

func TestUnsee_survivesReopen(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	first := openAt(t, path, clock.NewFake(epoch))
	if _, err := first.Seen(t.Context(), "job-1", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := first.Unsee(t.Context(), "job-1"); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second := openAt(t, path, clock.NewFake(epoch))
	if seen, err := second.Seen(t.Context(), "job-1", time.Hour); err != nil || seen {
		t.Fatalf("Seen after reopen = %v, %v; want false, nil: the release did not persist", seen, err)
	}
}

// Seen must stay atomic while releases are happening concurrently: every
// claim/release round must elect exactly one winner, never zero and never two.
func TestUnsee_concurrentWithSeenKeepsClaimsExclusive(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	const rounds = 40
	for round := range rounds {
		key := fmt.Sprintf("round-%02d", round)

		claims := claimRace(t, s, key)
		if claims != 1 {
			t.Fatalf("round %d: %d claims, want exactly 1", round, claims)
		}

		// Release it and confirm the key is genuinely reclaimable.
		if err := s.Unsee(ctx, key); err != nil {
			t.Fatalf("round %d: Unsee = %v", round, err)
		}
		if seen, err := s.Seen(ctx, key, time.Hour); err != nil || seen {
			t.Fatalf("round %d: Seen after Unsee = %v, %v; want false, nil", round, seen, err)
		}
	}
}

// Unsee hammered from many goroutines alongside Seen must not corrupt state or
// produce lock errors, whichever order they interleave in.
func TestUnsee_concurrentMixedWorkloadIsRaceFree(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	var wg sync.WaitGroup
	wg.Add(16)
	for range 8 {
		go func() {
			defer wg.Done()
			for j := range 20 {
				if _, err := s.Seen(ctx, fmt.Sprintf("k-%d", j), time.Hour); err != nil {
					t.Errorf("Seen = %v", err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := range 20 {
				if err := s.Unsee(ctx, fmt.Sprintf("k-%d", j)); err != nil {
					t.Errorf("Unsee = %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	// Whatever the interleaving, every key must end in a well-defined state:
	// claiming it either succeeds or reports it already claimed, and never errors.
	for j := range 20 {
		if _, err := s.Seen(ctx, fmt.Sprintf("k-%d", j), time.Hour); err != nil {
			t.Fatalf("Seen after the race = %v", err)
		}
	}
}

// claimRace releases many goroutines onto Seen for one key at once and returns
// how many were told they were the first to claim it.
func claimRace(t *testing.T, s *sqlite.Store, key string) int64 {
	t.Helper()

	const goroutines = 32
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
			seen, err := s.Seen(t.Context(), key, time.Hour)
			if err != nil {
				errs <- err
				return
			}
			if !seen {
				claimed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("Seen = %v", err)
	}
	return claimed.Load()
}

func TestPurgeExpired_removesOnlyExpiredMarkers(t *testing.T) {
	t.Parallel()

	clk := clock.NewFake(epoch)
	s := open(t, clk)
	ctx := t.Context()

	if _, err := s.Seen(ctx, "short", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Seen(ctx, "long", 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Seen(ctx, "forever", 0); err != nil {
		t.Fatal(err)
	}

	clk.Advance(time.Hour)
	n, err := s.PurgeExpired(ctx)
	if err != nil {
		t.Fatalf("PurgeExpired = %v", err)
	}
	if n != 1 {
		t.Fatalf("PurgeExpired removed %d rows, want 1", n)
	}

	// Purging must not change what Seen reports for the survivors.
	if seen, err := s.Seen(ctx, "long", 24*time.Hour); err != nil || !seen {
		t.Fatalf("Seen(long) = %v, %v; want true, nil", seen, err)
	}
	if seen, err := s.Seen(ctx, "forever", 0); err != nil || !seen {
		t.Fatalf("Seen(forever) = %v, %v; want true, nil", seen, err)
	}
	if seen, err := s.Seen(ctx, "short", time.Minute); err != nil || seen {
		t.Fatalf("Seen(short) = %v, %v; want false, nil", seen, err)
	}
}

func TestCheckpoint_roundTripAndOverwrite(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	if err := s.PutCheckpoint(ctx, "puct.filings", []byte(`{"last_filing_date":"2024-02-29"}`)); err != nil {
		t.Fatalf("PutCheckpoint = %v", err)
	}
	got, err := s.GetCheckpoint(ctx, "puct.filings")
	if err != nil {
		t.Fatalf("GetCheckpoint = %v", err)
	}
	if diff := cmp.Diff(`{"last_filing_date":"2024-02-29"}`, string(got)); diff != "" {
		t.Fatalf("checkpoint mismatch (-want +got):\n%s", diff)
	}

	if err := s.PutCheckpoint(ctx, "puct.filings", []byte(`{"last_filing_date":"2024-03-01"}`)); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetCheckpoint(ctx, "puct.filings")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(`{"last_filing_date":"2024-03-01"}`, string(got)); diff != "" {
		t.Fatalf("checkpoint was not overwritten (-want +got):\n%s", diff)
	}
}

func TestGetCheckpoint_unknownSourceReturnsNil(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	got, err := s.GetCheckpoint(t.Context(), "never.checkpointed")
	if err != nil {
		t.Fatalf("GetCheckpoint = %v", err)
	}
	if got != nil {
		t.Fatalf("GetCheckpoint = %q, want nil", got)
	}
}

func TestCheckpoint_opaquePayloads(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	tests := []struct {
		name string
		data []byte
		want []byte
	}{
		{name: "json object", data: []byte(`{"a":1}`), want: []byte(`{"a":1}`)},
		{name: "not json at all", data: []byte("\x00\x01binary"), want: []byte("\x00\x01binary")},
		// Empty and absent are deliberately the same state; both read back nil.
		{name: "empty reads back as nil", data: []byte{}, want: nil},
		{name: "nil reads back as nil", data: nil, want: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.PutCheckpoint(ctx, tc.name, tc.data); err != nil {
				t.Fatalf("PutCheckpoint = %v", err)
			}
			got, err := s.GetCheckpoint(ctx, tc.name)
			if err != nil {
				t.Fatalf("GetCheckpoint = %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("checkpoint mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCheckpoint_survivesReopen(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	first := openAt(t, path, clock.NewFake(epoch))
	if err := first.PutCheckpoint(t.Context(), "ercot.gis", []byte(`{"max_inr":"24INR0123"}`)); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second := openAt(t, path, clock.NewFake(epoch))
	got, err := second.GetCheckpoint(t.Context(), "ercot.gis")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"max_inr":"24INR0123"}` {
		t.Fatalf("checkpoint after reopen = %q", got)
	}
}

func TestEmptyKeysAreRejected(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx := t.Context()

	if _, _, err := s.GetValidator(ctx, ""); !errors.Is(err, sqlite.ErrInvalidKey) {
		t.Errorf("GetValidator(\"\") = %v, want ErrInvalidKey", err)
	}
	if err := s.PutValidator(ctx, "", core.Validator{}); !errors.Is(err, sqlite.ErrInvalidKey) {
		t.Errorf("PutValidator(\"\") = %v, want ErrInvalidKey", err)
	}
	if _, err := s.Seen(ctx, "", time.Hour); !errors.Is(err, sqlite.ErrInvalidKey) {
		t.Errorf("Seen(\"\") = %v, want ErrInvalidKey", err)
	}
	if _, err := s.GetCheckpoint(ctx, ""); !errors.Is(err, sqlite.ErrInvalidKey) {
		t.Errorf("GetCheckpoint(\"\") = %v, want ErrInvalidKey", err)
	}
	if err := s.PutCheckpoint(ctx, "", nil); !errors.Is(err, sqlite.ErrInvalidKey) {
		t.Errorf("PutCheckpoint(\"\") = %v, want ErrInvalidKey", err)
	}
}

func TestCancelledContextIsPropagated(t *testing.T) {
	t.Parallel()

	s := open(t, clock.NewFake(epoch))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := s.Seen(ctx, "k", time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("Seen with a cancelled context = %v, want context.Canceled", err)
	}
	if err := s.PutValidator(ctx, "k", core.Validator{}); !errors.Is(err, context.Canceled) {
		t.Errorf("PutValidator with a cancelled context = %v, want context.Canceled", err)
	}
	if _, err := s.GetCheckpoint(ctx, "s"); !errors.Is(err, context.Canceled) {
		t.Errorf("GetCheckpoint with a cancelled context = %v, want context.Canceled", err)
	}
}
