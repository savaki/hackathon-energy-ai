package dynamodb

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strconv"
	"sync"
	"testing"
	"time"

	awsddb "github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"
)

const testTable = "energy-crawler-state"

var baseTime = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func newTestStore(t *testing.T, f *fakeDDB) (*Store, *clock.Fake) {
	t.Helper()
	clk := clock.NewFake(baseTime)
	st, err := New(Options{Client: f, TableName: testTable, Clock: clk})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return st, clk
}

func TestNew_missingConfigurationIsRejected(t *testing.T) {
	t.Parallel()
	if _, err := New(Options{TableName: testTable}); !errors.Is(err, ErrNoClient) {
		t.Fatalf("New without a client = %v, want ErrNoClient", err)
	}
	if _, err := New(Options{Client: newFakeDDB()}); !errors.Is(err, ErrNoTable) {
		t.Fatalf("New without a table = %v, want ErrNoTable", err)
	}
	if _, err := New(Options{Client: newFakeDDB(), TableName: " "}); !errors.Is(err, ErrNoTable) {
		t.Fatalf("New with a blank table = %v, want ErrNoTable", err)
	}
}

func TestEmptyKeysAreRejected(t *testing.T) {
	t.Parallel()
	f := newFakeDDB()
	st, _ := newTestStore(t, f)
	ctx := context.Background()

	if _, _, err := st.GetValidator(ctx, ""); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("GetValidator: %v", err)
	}
	if err := st.PutValidator(ctx, "", core.Validator{}); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("PutValidator: %v", err)
	}
	if _, err := st.Seen(ctx, "", time.Hour); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("Seen: %v", err)
	}
	if err := st.Unsee(ctx, ""); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("Unsee: %v", err)
	}
	if _, err := st.GetCheckpoint(ctx, ""); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("GetCheckpoint: %v", err)
	}
	if err := st.PutCheckpoint(ctx, "", nil); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("PutCheckpoint: %v", err)
	}
	if f.getCalls+f.putCalls+f.deleteCalls != 0 {
		t.Fatalf("no service call should have been made")
	}
}

func TestValidator_roundTrips(t *testing.T) {
	t.Parallel()
	f := newFakeDDB()
	st, _ := newTestStore(t, f)
	ctx := context.Background()

	want := core.Validator{
		ETag:         `W/"abc123"`,
		LastModified: "Mon, 02 Jan 2006 15:04:05 GMT",
		ContentHash:  "9f86d081884c7d65",
		FetchedAt:    time.Date(2026, 2, 14, 8, 30, 0, 123456789, time.UTC),
	}
	if err := st.PutValidator(ctx, "ercot.gis:reports-index", want); err != nil {
		t.Fatalf("PutValidator: %v", err)
	}
	got, ok, err := st.GetValidator(ctx, "ercot.gis:reports-index")
	if err != nil {
		t.Fatalf("GetValidator: %v", err)
	}
	if !ok {
		t.Fatalf("GetValidator reported the validator missing")
	}
	if got.ETag != want.ETag || got.LastModified != want.LastModified || got.ContentHash != want.ContentHash {
		t.Fatalf("validator = %+v, want %+v", got, want)
	}
	if !got.FetchedAt.Equal(want.FetchedAt) {
		t.Fatalf("FetchedAt = %v, want %v (nanosecond precision must survive)", got.FetchedAt, want.FetchedAt)
	}
	if got.FetchedAt.Location() != time.UTC {
		t.Fatalf("FetchedAt zone = %v, want UTC", got.FetchedAt.Location())
	}
}

func TestGetValidator_absentIsNotAnError(t *testing.T) {
	t.Parallel()
	st, _ := newTestStore(t, newFakeDDB())
	got, ok, err := st.GetValidator(context.Background(), "nothing")
	if err != nil {
		t.Fatalf("GetValidator: %v", err)
	}
	if ok {
		t.Fatalf("GetValidator reported a validator that was never stored")
	}
	if got != (core.Validator{}) {
		t.Fatalf("validator = %+v, want the zero value", got)
	}
}

// Parity item 20.
func TestPutValidator_zeroFetchedAtIsFilledFromTheClock(t *testing.T) {
	t.Parallel()
	f := newFakeDDB()
	st, _ := newTestStore(t, f)
	ctx := context.Background()

	if err := st.PutValidator(ctx, "k", core.Validator{ETag: "x"}); err != nil {
		t.Fatalf("PutValidator: %v", err)
	}
	got, _, err := st.GetValidator(ctx, "k")
	if err != nil {
		t.Fatalf("GetValidator: %v", err)
	}
	if !got.FetchedAt.Equal(baseTime) {
		t.Fatalf("FetchedAt = %v, want the clock's %v", got.FetchedAt, baseTime)
	}
}

func TestGetValidator_corruptTimestampIsReportedNotSilentlyZeroed(t *testing.T) {
	t.Parallel()
	f := newFakeDDB()
	f.items[ValidatorPrefix+"k"] = map[string]types.AttributeValue{
		AttrPK:        &types.AttributeValueMemberS{Value: ValidatorPrefix + "k"},
		AttrFetchedAt: &types.AttributeValueMemberS{Value: "not a number"},
	}
	st, _ := newTestStore(t, f)
	if _, _, err := st.GetValidator(context.Background(), "k"); !errors.Is(err, ErrCorruptItem) {
		t.Fatalf("GetValidator = %v, want ErrCorruptItem", err)
	}
}

func TestSeen_firstCallClaimsAndSecondReportsAlreadySeen(t *testing.T) {
	t.Parallel()
	st, _ := newTestStore(t, newFakeDDB())
	ctx := context.Background()

	seen, err := st.Seen(ctx, "ercot.gis:2026-03", time.Hour)
	if err != nil {
		t.Fatalf("Seen: %v", err)
	}
	if seen {
		t.Fatalf("first Seen returned true; the key had never been marked")
	}
	seen, err = st.Seen(ctx, "ercot.gis:2026-03", time.Hour)
	if err != nil {
		t.Fatalf("Seen: %v", err)
	}
	if !seen {
		t.Fatalf("second Seen returned false; the marker is live")
	}
}

// The parity requirement singled out in the checklist: DynamoDB TTL is unix
// SECONDS. Storing the nanosecond value state/sqlite uses would put every expiry
// about thirty years out and nothing would ever be reaped.
func TestSeen_ttlIsStoredInUnixSecondsNotNanoseconds(t *testing.T) {
	t.Parallel()
	f := newFakeDDB()
	st, _ := newTestStore(t, f)

	const ttl = 24 * time.Hour
	if _, err := st.Seen(context.Background(), "k", ttl); err != nil {
		t.Fatalf("Seen: %v", err)
	}
	item, ok := f.item(SeenPrefix + "k")
	if !ok {
		t.Fatalf("no marker was stored")
	}

	got := numberOf(t, item, AttrExpiresAt)
	want := baseTime.Add(ttl).Unix()
	if got != want {
		t.Fatalf("%s = %d, want %d (unix seconds)", AttrExpiresAt, got, want)
	}
	if got == baseTime.Add(ttl).UnixNano() {
		t.Fatalf("%s was stored in nanoseconds; DynamoDB TTL requires seconds", AttrExpiresAt)
	}
	// A nanosecond value read as seconds lands around the year 51,000. Anything
	// beyond a few centuries means the unit is wrong.
	if time.Unix(got, 0).Year() > 2200 {
		t.Fatalf("%s = %d resolves to %v — that is a unit error, not a long TTL",
			AttrExpiresAt, got, time.Unix(got, 0).UTC())
	}
	// first_seen_at keeps nanosecond resolution, matching state/sqlite.
	if fs := numberOf(t, item, AttrFirstSeenAt); fs != baseTime.UnixNano() {
		t.Fatalf("%s = %d, want %d (nanoseconds)", AttrFirstSeenAt, fs, baseTime.UnixNano())
	}
}

func TestExpiryUnixSeconds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		now  time.Time
		ttl  time.Duration
		want int64
	}{
		{"whole seconds", now, time.Hour, now.Add(time.Hour).Unix()},
		{"sub-second rounds up so the marker never expires early", now, 1500 * time.Millisecond, now.Unix() + 2},
		{"a fractional now also rounds up", now.Add(500 * time.Millisecond), time.Second, now.Unix() + 2},
		// state/sqlite saturates to "never" once now+ttl passes the year 2262,
		// where its nanosecond representation runs out. DynamoDB has no such
		// limit, so the same TTL becomes a real far-future expiry. Both mean
		// permanent; the test pins the divergence rather than pretending it away.
		{"a maximal ttl yields a far-future expiry, not an overflow", now, math.MaxInt64, now.Add(math.MaxInt64).Unix() + 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := expiryUnixSeconds(tc.now, tc.ttl); got != tc.want {
				t.Fatalf("expiryUnixSeconds(%v, %v) = %d, want %d", tc.now, tc.ttl, got, tc.want)
			}
		})
	}
}

// Parity item 18.
func TestSeen_nonPositiveTTLOmitsTheExpiryAttributeAndNeverExpires(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ttl  time.Duration
	}{
		{"zero", 0},
		{"negative", -time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeDDB()
			st, clk := newTestStore(t, f)
			ctx := context.Background()

			if seen, err := st.Seen(ctx, "k", tc.ttl); err != nil || seen {
				t.Fatalf("Seen = %t, %v; want false, nil", seen, err)
			}
			item, _ := f.item(SeenPrefix + "k")
			if _, present := item[AttrExpiresAt]; present {
				t.Fatalf("%s must be omitted for a non-positive TTL, or the table's TTL will reap a permanent marker", AttrExpiresAt)
			}
			// Even a century later the marker still holds.
			clk.Advance(100 * 365 * 24 * time.Hour)
			if seen, err := st.Seen(ctx, "k", tc.ttl); err != nil || !seen {
				t.Fatalf("Seen after a century = %t, %v; want true, nil", seen, err)
			}
		})
	}
}

func TestSeen_expiredMarkerIsReclaimed(t *testing.T) {
	t.Parallel()
	f := newFakeDDB()
	st, clk := newTestStore(t, f)
	ctx := context.Background()

	if seen, err := st.Seen(ctx, "k", time.Minute); err != nil || seen {
		t.Fatalf("first Seen = %t, %v", seen, err)
	}
	clk.Advance(30 * time.Second)
	if seen, err := st.Seen(ctx, "k", time.Minute); err != nil || !seen {
		t.Fatalf("Seen inside the TTL = %t, %v; want true", seen, err)
	}
	// Past the TTL the marker is claimable again. DynamoDB may not have reaped
	// the item yet — up to 48 hours late — which is exactly why the condition
	// compares expires_at rather than relying on absence. The fake still holds
	// the item here, so this asserts the comparison, not the reaping.
	clk.Advance(2 * time.Minute)
	if _, still := f.item(SeenPrefix + "k"); !still {
		t.Fatalf("test setup: the fake should still hold the expired item")
	}
	if seen, err := st.Seen(ctx, "k", time.Minute); err != nil || seen {
		t.Fatalf("Seen after the TTL lapsed = %t, %v; want false", seen, err)
	}
}

// Two concurrent claimants, exactly one wins. This is the guarantee the SQLite
// implementation proves the same way.
func TestSeen_concurrentClaimantsProduceExactlyOneWinner(t *testing.T) {
	t.Parallel()
	for _, n := range []int{2, 10, 50} {
		t.Run(strconv.Itoa(n)+" claimants", func(t *testing.T) {
			t.Parallel()
			f := newFakeDDB()
			st, _ := newTestStore(t, f)

			var (
				start sync.WaitGroup
				done  sync.WaitGroup
				mu    sync.Mutex
				won   int
				errs  []error
			)
			start.Add(1)
			done.Add(n)
			for i := 0; i < n; i++ {
				go func() {
					defer done.Done()
					start.Wait()
					seen, err := st.Seen(context.Background(), "contended", time.Hour)
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						errs = append(errs, err)
						return
					}
					if !seen {
						won++
					}
				}()
			}
			start.Done()
			done.Wait()

			if len(errs) != 0 {
				t.Fatalf("Seen returned errors: %v", errs)
			}
			if won != 1 {
				t.Fatalf("%d of %d claimants won; exactly 1 must", won, n)
			}
		})
	}
}

// A guard against the concurrency test above becoming vacuous. It implements the
// read-then-write version the adapter deliberately does not use and asserts that
// it does hand out more than one claim against the same fake. If this ever stops
// failing, the fake has become too serialised to prove anything.
func TestSeen_naiveReadThenWriteHandsOutMultipleClaims(t *testing.T) {
	t.Parallel()
	const n = 10
	f := newFakeDDB()
	ctx := context.Background()

	var (
		start   sync.WaitGroup
		allRead sync.WaitGroup
		done    sync.WaitGroup
		mu      sync.Mutex
		won     int
	)
	start.Add(1)
	allRead.Add(n)
	done.Add(n)

	for i := 0; i < n; i++ {
		go func() {
			defer done.Done()
			start.Wait()

			// Step 1: read. This is the step the real implementation does not do.
			out, err := f.GetItem(ctx, &awsddb.GetItemInput{
				TableName: strPtr(testTable),
				Key:       pkKey(SeenPrefix + "contended"),
			})
			if err != nil {
				t.Errorf("GetItem: %v", err)
				return
			}
			claimed := len(out.Item) == 0

			// Every goroutine has now read; the window between test and claim is
			// held open deliberately so the race is exhibited every run rather
			// than occasionally.
			allRead.Done()
			allRead.Wait()

			// Step 2: write, unconditionally.
			if claimed {
				if _, err := f.PutItem(ctx, &awsddb.PutItemInput{
					TableName: strPtr(testTable),
					Item:      pkKey(SeenPrefix + "contended"),
				}); err != nil {
					t.Errorf("PutItem: %v", err)
					return
				}
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	start.Done()
	done.Wait()

	if won <= 1 {
		t.Fatalf("the naive read-then-write claimed %d times; it must exceed 1, or the "+
			"conditional-put test above is not proving anything", won)
	}
}

// Parity item 16 and the STATUS.md note: absence is not an error, and no
// condition may be attached.
func TestUnsee_onAnAbsentKeyIsNotAnError(t *testing.T) {
	t.Parallel()
	f := newFakeDDB()
	st, _ := newTestStore(t, f)

	if err := st.Unsee(context.Background(), "never-claimed"); err != nil {
		t.Fatalf("Unsee on an absent key = %v, want nil: Unsee runs on failure paths", err)
	}
	if f.lastDelete.ConditionExpression != nil {
		t.Fatalf("Unsee must not send a condition expression, got %q", *f.lastDelete.ConditionExpression)
	}
}

func TestUnsee_releasesAClaimSoTheWorkIsRedone(t *testing.T) {
	t.Parallel()
	st, _ := newTestStore(t, newFakeDDB())
	ctx := context.Background()

	if seen, err := st.Seen(ctx, "k", time.Hour); err != nil || seen {
		t.Fatalf("first Seen = %t, %v", seen, err)
	}
	if err := st.Unsee(ctx, "k"); err != nil {
		t.Fatalf("Unsee: %v", err)
	}
	if seen, err := st.Seen(ctx, "k", time.Hour); err != nil || seen {
		t.Fatalf("Seen after Unsee = %t, %v; want false — the claim was released", seen, err)
	}
}

func TestUnsee_isIdempotent(t *testing.T) {
	t.Parallel()
	st, _ := newTestStore(t, newFakeDDB())
	ctx := context.Background()
	if _, err := st.Seen(ctx, "k", time.Hour); err != nil {
		t.Fatalf("Seen: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err := st.Unsee(ctx, "k"); err != nil {
			t.Fatalf("Unsee call %d = %v, want nil", i, err)
		}
	}
}

func TestUnsee_serviceErrorsAreStillReported(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("throttled")
	f := newFakeDDB()
	f.deleteErr = sentinel
	st, _ := newTestStore(t, f)
	if err := st.Unsee(context.Background(), "k"); !errors.Is(err, sentinel) {
		t.Fatalf("Unsee = %v, want it to wrap %v", err, sentinel)
	}
}

func TestSeen_serviceErrorsAreNotMistakenForAConditionFailure(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("ProvisionedThroughputExceeded")
	f := newFakeDDB()
	f.putErr = sentinel
	st, _ := newTestStore(t, f)

	seen, err := st.Seen(context.Background(), "k", time.Hour)
	if seen {
		t.Fatalf("a throttle must not be reported as 'already seen' — that would skip the work")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("Seen = %v, want it to wrap %v", err, sentinel)
	}
}

func TestCheckpoint_roundTrips(t *testing.T) {
	t.Parallel()
	st, _ := newTestStore(t, newFakeDDB())
	ctx := context.Background()

	want := []byte(`{"last_filing_date":"2026-02-28","max_agreement":41822}`)
	if err := st.PutCheckpoint(ctx, "puct.filings", want); err != nil {
		t.Fatalf("PutCheckpoint: %v", err)
	}
	got, err := st.GetCheckpoint(ctx, "puct.filings")
	if err != nil {
		t.Fatalf("GetCheckpoint: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("checkpoint = %q, want %q", got, want)
	}
}

// Parity item 19: "no checkpoint" and "empty checkpoint" are one state on both
// sides.
func TestGetCheckpoint_absentAndEmptyAreIndistinguishable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		write func(*testing.T, *Store)
	}{
		{"never written", func(*testing.T, *Store) {}},
		{"written as nil", func(t *testing.T, st *Store) {
			if err := st.PutCheckpoint(context.Background(), "s", nil); err != nil {
				t.Fatalf("PutCheckpoint: %v", err)
			}
		}},
		{"written as empty", func(t *testing.T, st *Store) {
			if err := st.PutCheckpoint(context.Background(), "s", []byte{}); err != nil {
				t.Fatalf("PutCheckpoint: %v", err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, _ := newTestStore(t, newFakeDDB())
			tc.write(t, st)
			got, err := st.GetCheckpoint(context.Background(), "s")
			if err != nil {
				t.Fatalf("GetCheckpoint: %v", err)
			}
			if got != nil {
				t.Fatalf("GetCheckpoint = %q, want nil", got)
			}
		})
	}
}

func TestGetCheckpoint_corruptDataAttributeIsReported(t *testing.T) {
	t.Parallel()
	f := newFakeDDB()
	f.items[CheckpointPrefix+"s"] = map[string]types.AttributeValue{
		AttrPK:   &types.AttributeValueMemberS{Value: CheckpointPrefix + "s"},
		AttrData: &types.AttributeValueMemberS{Value: "should have been binary"},
	}
	st, _ := newTestStore(t, f)
	if _, err := st.GetCheckpoint(context.Background(), "s"); !errors.Is(err, ErrCorruptItem) {
		t.Fatalf("GetCheckpoint = %v, want ErrCorruptItem", err)
	}
}

// The three record kinds share one table; a validator, a marker and a checkpoint
// with the same name must not collide.
func TestRecordKindsDoNotCollideOnAKeyName(t *testing.T) {
	t.Parallel()
	f := newFakeDDB()
	st, _ := newTestStore(t, f)
	ctx := context.Background()
	const name = "ercot.gis"

	if err := st.PutValidator(ctx, name, core.Validator{ETag: "v"}); err != nil {
		t.Fatalf("PutValidator: %v", err)
	}
	if _, err := st.Seen(ctx, name, time.Hour); err != nil {
		t.Fatalf("Seen: %v", err)
	}
	if err := st.PutCheckpoint(ctx, name, []byte("cp")); err != nil {
		t.Fatalf("PutCheckpoint: %v", err)
	}

	v, ok, err := st.GetValidator(ctx, name)
	if err != nil || !ok || v.ETag != "v" {
		t.Fatalf("validator = %+v, %t, %v", v, ok, err)
	}
	cp, err := st.GetCheckpoint(ctx, name)
	if err != nil || string(cp) != "cp" {
		t.Fatalf("checkpoint = %q, %v", cp, err)
	}
	if seen, err := st.Seen(ctx, name, time.Hour); err != nil || !seen {
		t.Fatalf("marker = %t, %v; want true", seen, err)
	}
	for _, pk := range []string{ValidatorPrefix + name, SeenPrefix + name, CheckpointPrefix + name} {
		if _, present := f.item(pk); !present {
			t.Fatalf("no item stored under %q", pk)
		}
	}
}

func TestTableName(t *testing.T) {
	t.Parallel()
	st, _ := newTestStore(t, newFakeDDB())
	if st.TableName() != testTable {
		t.Fatalf("TableName() = %q, want %q", st.TableName(), testTable)
	}
}
