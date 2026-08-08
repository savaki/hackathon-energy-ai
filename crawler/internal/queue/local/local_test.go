package local_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/queue/local"
)

var epoch = time.Date(2024, time.March, 1, 12, 0, 0, 0, time.UTC)

// newQueue returns a queue rooted in a fresh temp dir with a fake clock.
func newQueue(t *testing.T, opts local.Options) (*local.Queue, *clock.Fake) {
	t.Helper()
	if opts.Root == "" {
		opts.Root = filepath.Join(t.TempDir(), "queue")
	}
	clk, ok := opts.Clock.(*clock.Fake)
	if !ok {
		clk = clock.NewFake(epoch)
		opts.Clock = clk
	}
	q, err := local.New(opts)
	if err != nil {
		t.Fatalf("New = %v", err)
	}
	t.Cleanup(func() {
		if err := q.Close(); err != nil {
			t.Errorf("Close = %v", err)
		}
	})
	return q, clk
}

func job(id string, opts ...func(*core.Job)) core.Job {
	j := core.Job{ID: id, Source: "ercot.gis", Kind: core.KindFetch, Params: map[string]string{"url": "https://example.test/" + id}}
	for _, o := range opts {
		o(&j)
	}
	return j
}

func withPriority(p int) func(*core.Job) {
	return func(j *core.Job) { j.Priority = p }
}

func enqueue(t *testing.T, q *local.Queue, jobs ...core.Job) {
	t.Helper()
	if err := q.Enqueue(t.Context(), jobs); err != nil {
		t.Fatalf("Enqueue = %v", err)
	}
}

func receive(t *testing.T, q *local.Queue, max int) []core.Message {
	t.Helper()
	msgs, err := q.Receive(t.Context(), max)
	if err != nil {
		t.Fatalf("Receive = %v", err)
	}
	return msgs
}

func ids(msgs []core.Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.Job.ID
	}
	return out
}

func TestEnqueueReceive_roundTripsTheJobIntact(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	want := core.Job{
		ID:         "job-1",
		Source:     "puct.filings",
		Kind:       core.KindDiscover,
		Params:     map[string]string{"control_number": "56789", "page": "2"},
		Priority:   7,
		EnqueuedAt: epoch,
	}
	enqueue(t, q, want)

	msgs := receive(t, q, 10)
	if len(msgs) != 1 {
		t.Fatalf("Receive returned %d messages, want 1", len(msgs))
	}
	got := msgs[0].Job
	want.Attempt = 1 // the runtime stamps the delivery count
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("job mismatch (-want +got):\n%s", diff)
	}
	if msgs[0].Handle == "" {
		t.Fatal("Receive returned an empty handle")
	}
}

func TestEnqueue_setsEnqueuedAtFromTheClockWhenUnset(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	enqueue(t, q, job("job-1"))

	msgs := receive(t, q, 1)
	if got := msgs[0].Job.EnqueuedAt; !got.Equal(epoch) {
		t.Fatalf("EnqueuedAt = %v, want %v", got, epoch)
	}
}

func TestEnqueue_rejectsJobsThatCannotBeDispatched(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	tests := []struct {
		name string
		job  core.Job
	}{
		{"no source", core.Job{ID: "a", Kind: core.KindFetch}},
		{"no kind", core.Job{ID: "a", Source: "ercot.gis"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := q.Enqueue(t.Context(), []core.Job{tc.job}); !errors.Is(err, local.ErrInvalidJob) {
				t.Fatalf("Enqueue = %v, want ErrInvalidJob", err)
			}
		})
	}
}

func TestEnqueue_emptyIDIsDerivedDeterministically(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	j := core.Job{Source: "ercot.gis", Kind: core.KindFetch, Params: map[string]string{"a": "1", "b": "2"}}
	enqueue(t, q, j)

	msgs := receive(t, q, 10)
	if len(msgs) != 1 {
		t.Fatalf("Receive returned %d messages, want 1", len(msgs))
	}
	if got, want := msgs[0].Job.ID, local.DeriveID(j); got != want {
		t.Fatalf("derived ID = %q, want %q", got, want)
	}
	if msgs[0].Job.ID == "" {
		t.Fatal("job was stored with an empty ID")
	}
}

func TestDeriveID_isStableAndDiscriminating(t *testing.T) {
	t.Parallel()

	base := core.Job{Source: "ercot.gis", Kind: core.KindFetch, Params: map[string]string{"a": "1", "b": "2"}}

	// Map iteration order must not leak into the hash.
	for range 20 {
		if got, want := local.DeriveID(base), local.DeriveID(base); got != want {
			t.Fatalf("DeriveID is unstable: %q != %q", got, want)
		}
	}
	// Fields the ID is derived from must all change it.
	reordered := core.Job{Source: "ercot.gis", Kind: core.KindFetch, Params: map[string]string{"b": "2", "a": "1"}}
	if local.DeriveID(base) != local.DeriveID(reordered) {
		t.Fatal("DeriveID depends on map ordering")
	}
	for name, other := range map[string]core.Job{
		"different source": {Source: "puct.filings", Kind: core.KindFetch, Params: base.Params},
		"different kind":   {Source: "ercot.gis", Kind: core.KindParse, Params: base.Params},
		"different params": {Source: "ercot.gis", Kind: core.KindFetch, Params: map[string]string{"a": "1", "b": "3"}},
		"missing param":    {Source: "ercot.gis", Kind: core.KindFetch, Params: map[string]string{"a": "1"}},
	} {
		if local.DeriveID(base) == local.DeriveID(other) {
			t.Errorf("DeriveID collides with a job having a %s", name)
		}
	}
}

// SQS parity is the default: the same job enqueued twice is delivered twice. A
// crawler whose Handle is not genuinely idempotent must break locally, not only
// in production.
func TestEnqueue_admitsDuplicatesByDefault(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	enqueue(t, q, job("job-1"), job("job-1"), job("job-2"))
	enqueue(t, q, job("job-1"))

	want := []string{"job-1", "job-1", "job-1", "job-2"}
	got := ids(receive(t, q, 10))
	sort.Strings(got)
	if !cmp.Equal(want, got) {
		t.Fatalf("Receive = %v, want %v: duplicates must survive by default", got, want)
	}
	if st := q.Stats(); st.Leased != 4 {
		t.Fatalf("Stats = %+v, want 4 leased", st)
	}
}

// Each duplicate is an independent message with its own handle and its own
// lease; acknowledging one must not acknowledge the others.
func TestEnqueue_duplicatesAreIndependentMessages(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{VisibilityTimeout: time.Hour})
	enqueue(t, q, job("job-1"), job("job-1"))

	msgs := receive(t, q, 10)
	if len(msgs) != 2 {
		t.Fatalf("Receive returned %d messages, want 2", len(msgs))
	}
	if msgs[0].Handle == msgs[1].Handle {
		t.Fatal("duplicate jobs share a handle; acknowledging one would acknowledge both")
	}

	if err := q.Delete(t.Context(), msgs[0]); err != nil {
		t.Fatalf("Delete = %v", err)
	}
	if st := q.Stats(); st != (local.Stats{Leased: 1}) {
		t.Fatalf("Stats = %+v, want exactly one message still leased", st)
	}
	if err := q.Delete(t.Context(), msgs[1]); err != nil {
		t.Fatalf("Delete of the second duplicate = %v", err)
	}
	if st := q.Stats(); st != (local.Stats{}) {
		t.Fatalf("Stats = %+v, want an empty spool", st)
	}
}

// The whole point of the flag: a restart must not change which jobs run.
func TestRestart_duplicatesSurviveWhenDedupeIsOff(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "queue")
	first, _ := newQueue(t, local.Options{Root: root})
	enqueue(t, first, job("job-1"), job("job-1"), job("job-2"))
	if st := first.Stats(); st.Pending != 3 {
		t.Fatalf("Stats before restart = %+v, want 3 pending", st)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, _ := newQueue(t, local.Options{Root: root})
	if st := second.Stats(); st.Pending != 3 || st.Dead != 0 {
		t.Fatalf("Stats after restart = %+v, want 3 pending and 0 dead: a restart dropped a duplicate", st)
	}
	want := []string{"job-1", "job-1", "job-2"}
	got := ids(receive(t, second, 10))
	sort.Strings(got)
	if !cmp.Equal(want, got) {
		t.Fatalf("after restart Receive = %v, want %v", got, want)
	}
}

func TestEnqueue_deduplicatesByJobIDWhenEnabled(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{DedupeOnEnqueue: true})
	enqueue(t, q, job("job-1"), job("job-1"), job("job-2"))
	enqueue(t, q, job("job-1"))

	if got := ids(receive(t, q, 10)); !cmp.Equal([]string{"job-1", "job-2"}, got) {
		t.Fatalf("Receive = %v, want [job-1 job-2]", got)
	}
}

func TestEnqueue_deduplicatesAgainstInFlightJobsWhenEnabled(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{DedupeOnEnqueue: true})
	enqueue(t, q, job("job-1"))
	msgs := receive(t, q, 1) // job-1 is now leased, not pending

	enqueue(t, q, job("job-1"))
	if got := receive(t, q, 10); len(got) != 0 {
		t.Fatalf("Receive returned %v, want nothing: an in-flight job was duplicated", ids(got))
	}

	// Once acknowledged, the same ID may legitimately be enqueued again.
	if err := q.Delete(t.Context(), msgs[0]); err != nil {
		t.Fatalf("Delete = %v", err)
	}
	enqueue(t, q, job("job-1"))
	if got := ids(receive(t, q, 10)); !cmp.Equal([]string{"job-1"}, got) {
		t.Fatalf("Receive = %v, want [job-1] after the original was acknowledged", got)
	}
}

// Reload honours the flag in the other direction too: a spool written without
// dedupe and reopened with it must be reconciled, not silently half-applied.
func TestRestart_duplicateSpoolFilesAreQuarantinedWhenDedupeIsOn(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "queue")
	first, _ := newQueue(t, local.Options{Root: root})
	enqueue(t, first, job("job-1"), job("job-1"), job("job-2"))
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, _ := newQueue(t, local.Options{Root: root, DedupeOnEnqueue: true})
	if st := second.Stats(); st.Pending != 2 || st.Dead != 1 {
		t.Fatalf("Stats = %+v, want 2 pending and 1 quarantined", st)
	}
	if got := ids(receive(t, second, 10)); !cmp.Equal([]string{"job-1", "job-2"}, got) {
		t.Fatalf("Receive = %v, want [job-1 job-2]", got)
	}
}

// Dedupe is keyed on the ID, so a job with no ID must still be deduplicated via
// its derived one rather than slipping past the check.
func TestEnqueue_derivedIDsAreDeduplicatedWhenEnabled(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{DedupeOnEnqueue: true})
	j := core.Job{Source: "ercot.gis", Kind: core.KindFetch, Params: map[string]string{"url": "u"}}
	enqueue(t, q, j, j)

	if got := receive(t, q, 10); len(got) != 1 {
		t.Fatalf("Receive returned %d messages, want 1: derived IDs were not deduplicated", len(got))
	}
}

func TestReceive_honoursPriorityThenEnqueueOrder(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	enqueue(t,
		q,
		job("low-1", withPriority(0)),
		job("high-1", withPriority(10)),
		job("mid-1", withPriority(5)),
		job("high-2", withPriority(10)),
		job("low-2", withPriority(0)),
		job("urgent", withPriority(100)),
	)

	want := []string{"urgent", "high-1", "high-2", "mid-1", "low-1", "low-2"}
	if got := ids(receive(t, q, 10)); !cmp.Equal(want, got) {
		t.Fatalf("delivery order = %v, want %v", got, want)
	}
}

func TestReceive_negativePriorityRunsLast(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	enqueue(t, q, job("deprioritised", withPriority(-5)), job("normal", withPriority(0)))

	want := []string{"normal", "deprioritised"}
	if got := ids(receive(t, q, 10)); !cmp.Equal(want, got) {
		t.Fatalf("delivery order = %v, want %v", got, want)
	}
}

func TestReceive_respectsMaxAndReturnsNothingWhenEmpty(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	for i := range 5 {
		enqueue(t, q, job(fmt.Sprintf("job-%d", i)))
	}

	if got := receive(t, q, 2); len(got) != 2 {
		t.Fatalf("Receive(2) returned %d messages, want 2", len(got))
	}
	if got := receive(t, q, 10); len(got) != 3 {
		t.Fatalf("Receive(10) returned %d messages, want the remaining 3", len(got))
	}
	if got := receive(t, q, 10); len(got) != 0 {
		t.Fatalf("Receive on a drained queue returned %v, want nothing", ids(got))
	}
}

func TestReceive_nonPositiveMaxReturnsNothing(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	enqueue(t, q, job("job-1"))

	for _, max := range []int{0, -1} {
		if got := receive(t, q, max); len(got) != 0 {
			t.Errorf("Receive(%d) = %v, want nothing", max, ids(got))
		}
	}
	// The job must still be there.
	if got := receive(t, q, 1); len(got) != 1 {
		t.Fatal("a non-positive max consumed the job")
	}
}

// A leased job is invisible to everyone else until its lease expires.
func TestReceive_leasedJobIsNotRedeliveredBeforeTheTimeout(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: 30 * time.Second})
	enqueue(t, q, job("job-1"))

	if got := receive(t, q, 10); len(got) != 1 {
		t.Fatalf("first Receive returned %d messages, want 1", len(got))
	}
	if got := receive(t, q, 10); len(got) != 0 {
		t.Fatalf("leased job was redelivered immediately: %v", ids(got))
	}

	clk.Advance(29 * time.Second)
	if got := receive(t, q, 10); len(got) != 0 {
		t.Fatalf("leased job was redelivered before its lease expired: %v", ids(got))
	}
}

func TestReceive_expiredLeaseIsRedelivered(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: 30 * time.Second})
	enqueue(t, q, job("job-1"))

	first := receive(t, q, 1)
	clk.Advance(30 * time.Second)

	second := receive(t, q, 1)
	if len(second) != 1 {
		t.Fatalf("expired lease was not redelivered (got %d messages)", len(second))
	}
	if second[0].Job.ID != "job-1" {
		t.Fatalf("redelivered job = %q, want job-1", second[0].Job.ID)
	}
	if second[0].Job.Attempt != 2 {
		t.Fatalf("redelivered Attempt = %d, want 2", second[0].Job.Attempt)
	}
	if second[0].Handle == first[0].Handle {
		t.Fatal("redelivery reused the previous handle; a stale Delete would be accepted")
	}
}

func TestDelete_acknowledgesAndRemovesFromDisk(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: time.Second})
	enqueue(t, q, job("job-1"))

	msgs := receive(t, q, 1)
	if err := q.Delete(t.Context(), msgs[0]); err != nil {
		t.Fatalf("Delete = %v", err)
	}

	clk.Advance(time.Hour) // an acknowledged job must never come back
	if got := receive(t, q, 10); len(got) != 0 {
		t.Fatalf("deleted job was redelivered: %v", ids(got))
	}
	if got := q.Stats(); got != (local.Stats{}) {
		t.Fatalf("Stats = %+v, want an empty spool", got)
	}
	assertSpoolFileCount(t, q, "jobs", 0)
}

func TestDelete_rejectsHandlesItDoesNotOwn(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: 30 * time.Second})
	enqueue(t, q, job("job-1"))
	msgs := receive(t, q, 1)

	tests := []struct {
		name    string
		prepare func() core.Message
	}{
		{
			name:    "handle that never existed",
			prepare: func() core.Message { return core.Message{Handle: "made-up"} },
		},
		{
			name:    "empty handle",
			prepare: func() core.Message { return core.Message{} },
		},
		{
			name: "handle whose lease expired and was redelivered",
			prepare: func() core.Message {
				stale := msgs[0]
				clk.Advance(31 * time.Second)
				receive(t, q, 1) // someone else now owns the job
				return stale
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := q.Delete(t.Context(), tc.prepare()); !errors.Is(err, local.ErrUnknownHandle) {
				t.Fatalf("Delete = %v, want ErrUnknownHandle", err)
			}
		})
	}
}

func TestDelete_isNotIdempotentAndSaysSo(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	enqueue(t, q, job("job-1"))
	msgs := receive(t, q, 1)

	if err := q.Delete(t.Context(), msgs[0]); err != nil {
		t.Fatalf("first Delete = %v", err)
	}
	if err := q.Delete(t.Context(), msgs[0]); !errors.Is(err, local.ErrUnknownHandle) {
		t.Fatalf("second Delete = %v, want ErrUnknownHandle", err)
	}
}

// SQS parity: a receipt handle survives its visibility timeout and only dies on
// redelivery. A worker that overran but finished first may still acknowledge.
func TestDelete_succeedsAfterLeaseExpiryWhenNobodyElseTookTheJob(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: 30 * time.Second})
	enqueue(t, q, job("job-1"))
	msgs := receive(t, q, 1)

	clk.Advance(time.Hour) // the lease lapsed, but no Receive has run since

	if err := q.Delete(t.Context(), msgs[0]); err != nil {
		t.Fatalf("Delete after lease expiry = %v, want nil", err)
	}
	if got := receive(t, q, 10); len(got) != 0 {
		t.Fatalf("job survived acknowledgement: %v", ids(got))
	}
	if got := q.Stats(); got != (local.Stats{}) {
		t.Fatalf("Stats = %+v, want an empty spool", got)
	}
}

// A lapsed lease cannot be renewed: the job is queued again and any Receive may
// take it, so Extend must not claim exclusivity it no longer has. This also
// guards the internal bookkeeping — renewing a job that has moved back to the
// pending heap would index the wrong heap.
func TestExtend_refusesToRenewALapsedLease(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: 30 * time.Second})
	enqueue(t, q, job("job-1"), job("job-2"))
	msgs := receive(t, q, 2)

	clk.Advance(31 * time.Second)

	for _, m := range msgs {
		if err := q.Extend(t.Context(), m, time.Hour); !errors.Is(err, local.ErrUnknownHandle) {
			t.Fatalf("Extend on a lapsed lease = %v, want ErrUnknownHandle", err)
		}
	}

	// The queue must still be entirely functional afterwards.
	if got := q.Stats(); got != (local.Stats{Pending: 2}) {
		t.Fatalf("Stats = %+v, want 2 pending", got)
	}
	redelivered := receive(t, q, 10)
	if len(redelivered) != 2 {
		t.Fatalf("Receive returned %d messages, want 2", len(redelivered))
	}
	for _, m := range redelivered {
		if err := q.Extend(t.Context(), m, time.Hour); err != nil {
			t.Fatalf("Extend on a fresh lease = %v", err)
		}
		if err := q.Delete(t.Context(), m); err != nil {
			t.Fatalf("Delete = %v", err)
		}
	}
	if got := q.Stats(); got != (local.Stats{}) {
		t.Fatalf("Stats = %+v, want an empty spool", got)
	}
}

func TestExtend_renewsTheLease(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: 30 * time.Second})
	enqueue(t, q, job("job-1"))
	msgs := receive(t, q, 1)

	clk.Advance(25 * time.Second)
	if err := q.Extend(t.Context(), msgs[0], 5*time.Minute); err != nil {
		t.Fatalf("Extend = %v", err)
	}

	clk.Advance(time.Minute) // well past the original 30s lease
	if got := receive(t, q, 10); len(got) != 0 {
		t.Fatalf("job was redelivered despite an extended lease: %v", ids(got))
	}

	clk.Advance(5 * time.Minute)
	if got := receive(t, q, 10); len(got) != 1 {
		t.Fatalf("job was not redelivered after the extension elapsed (got %d)", len(got))
	}
}

func TestExtend_zeroDurationReturnsTheJobImmediately(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{VisibilityTimeout: time.Hour})
	enqueue(t, q, job("job-1"))
	msgs := receive(t, q, 1)

	if err := q.Extend(t.Context(), msgs[0], 0); err != nil {
		t.Fatalf("Extend = %v", err)
	}
	got := receive(t, q, 10)
	if len(got) != 1 {
		t.Fatalf("Extend(0) did not return the job to the queue (got %d messages)", len(got))
	}
	if got[0].Job.Attempt != 2 {
		t.Fatalf("Attempt = %d, want 2", got[0].Job.Attempt)
	}
}

func TestExtend_shortensALeaseWhenGivenASmallerDuration(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: time.Hour})
	enqueue(t, q, job("job-1"))
	msgs := receive(t, q, 1)

	if err := q.Extend(t.Context(), msgs[0], time.Minute); err != nil {
		t.Fatalf("Extend = %v", err)
	}
	clk.Advance(time.Minute)
	if got := receive(t, q, 10); len(got) != 1 {
		t.Fatalf("shortened lease did not expire (got %d messages)", len(got))
	}
}

func TestExtend_rejectsInvalidInput(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	enqueue(t, q, job("job-1"))
	msgs := receive(t, q, 1)

	if err := q.Extend(t.Context(), core.Message{Handle: "nope"}, time.Minute); !errors.Is(err, local.ErrUnknownHandle) {
		t.Errorf("Extend with an unknown handle = %v, want ErrUnknownHandle", err)
	}
	if err := q.Extend(t.Context(), msgs[0], -time.Second); err == nil {
		t.Error("Extend with a negative duration returned nil error")
	}
}

func TestMaxAttempts_deadLettersAfterExhaustingDeliveries(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: 10 * time.Second, MaxAttempts: 3})
	enqueue(t, q, job("poison"))

	for attempt := 1; attempt <= 3; attempt++ {
		msgs := receive(t, q, 10)
		if len(msgs) != 1 {
			t.Fatalf("attempt %d: Receive returned %d messages, want 1", attempt, len(msgs))
		}
		if got := msgs[0].Job.Attempt; got != attempt {
			t.Fatalf("attempt %d: Job.Attempt = %d", attempt, got)
		}
		clk.Advance(10 * time.Second) // the worker died without acknowledging
	}

	// The fourth delivery would exceed MaxAttempts, so the job is retired.
	if got := receive(t, q, 10); len(got) != 0 {
		t.Fatalf("Receive = %v, want nothing: the job should have been dead-lettered", ids(got))
	}
	if got := q.Stats(); got.Dead != 1 || got.Pending != 0 || got.Leased != 0 {
		t.Fatalf("Stats = %+v, want 1 dead and nothing else", got)
	}

	dead, err := q.DeadJobs(t.Context())
	if err != nil {
		t.Fatalf("DeadJobs = %v", err)
	}
	if len(dead) != 1 {
		t.Fatalf("DeadJobs returned %d jobs, want 1", len(dead))
	}
	if dead[0].Job.ID != "poison" {
		t.Errorf("dead job ID = %q, want poison", dead[0].Job.ID)
	}
	if dead[0].Attempts != 4 {
		t.Errorf("dead job Attempts = %d, want 4 (the delivery that was refused)", dead[0].Attempts)
	}
	if dead[0].Reason == "" {
		t.Error("dead job carries no reason")
	}
	if !dead[0].DeadAt.Equal(clk.Now()) {
		t.Errorf("DeadAt = %v, want %v", dead[0].DeadAt, clk.Now())
	}
	assertSpoolFileCount(t, q, "jobs", 0)
	assertSpoolFileCount(t, q, "dead", 1)
}

func TestMaxAttempts_acknowledgingResetsNothingButRemovesTheJob(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: time.Second, MaxAttempts: 2})
	enqueue(t, q, job("job-1"))

	receive(t, q, 1)             // attempt 1, abandoned
	clk.Advance(2 * time.Second) //
	msgs := receive(t, q, 1)     // attempt 2, acknowledged
	if err := q.Delete(t.Context(), msgs[0]); err != nil {
		t.Fatalf("Delete = %v", err)
	}

	if got := q.Stats(); got.Dead != 0 {
		t.Fatalf("Stats = %+v, want nothing dead-lettered", got)
	}
}

func TestMaxAttempts_negativeDisablesDeadLettering(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: time.Second, MaxAttempts: -1})
	enqueue(t, q, job("immortal"))

	for i := range 20 {
		msgs := receive(t, q, 1)
		if len(msgs) != 1 {
			t.Fatalf("delivery %d: got %d messages, want 1", i, len(msgs))
		}
		clk.Advance(time.Second)
	}
	if got := q.Stats(); got.Dead != 0 {
		t.Fatalf("Stats = %+v, want nothing dead-lettered", got)
	}
}

// The point of a spool: kill the process, start again, lose nothing.
func TestRestart_pendingJobsSurvive(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "queue")
	first, _ := newQueue(t, local.Options{Root: root})
	enqueue(t, first,
		job("low", withPriority(0)),
		job("high", withPriority(9)),
		job("mid", withPriority(4)),
	)
	if err := first.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}

	second, _ := newQueue(t, local.Options{Root: root})
	want := []string{"high", "mid", "low"}
	if got := ids(receive(t, second, 10)); !cmp.Equal(want, got) {
		t.Fatalf("after restart delivery order = %v, want %v", got, want)
	}
}

func TestRestart_jobParamsAndPrioritySurviveVerbatim(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "queue")
	want := core.Job{
		ID:         "job-1",
		Source:     "tceq.permits",
		Kind:       core.KindParse,
		Params:     map[string]string{"artifact_key": "raw/tceq/2024/03/01/abc-permit.pdf", "page": "3"},
		Priority:   2,
		EnqueuedAt: epoch,
	}
	first, _ := newQueue(t, local.Options{Root: root})
	enqueue(t, first, want)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, _ := newQueue(t, local.Options{Root: root})
	msgs := receive(t, second, 1)
	want.Attempt = 1
	if diff := cmp.Diff(want, msgs[0].Job); diff != "" {
		t.Fatalf("job did not survive a restart intact (-want +got):\n%s", diff)
	}
}

// A crash leaves leases nobody will ever renew. They must not strand the job
// for a timeout that no longer has an owner.
func TestRestart_leasedJobsBecomeVisibleImmediately(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "queue")
	first, _ := newQueue(t, local.Options{Root: root, VisibilityTimeout: time.Hour})
	enqueue(t, first, job("job-1"))
	receive(t, first, 1) // leased for an hour, then the process dies
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, _ := newQueue(t, local.Options{Root: root, VisibilityTimeout: time.Hour})
	msgs := receive(t, second, 10)
	if len(msgs) != 1 {
		t.Fatalf("Receive after restart returned %d messages, want 1", len(msgs))
	}
	if got := msgs[0].Job.Attempt; got != 2 {
		t.Fatalf("Attempt after restart = %d, want 2: the crashed delivery must still count", got)
	}
}

// Otherwise a job that kills its worker on every delivery loops forever, since
// each restart would forgive its history.
func TestRestart_attemptCountsPersistSoPoisonJobsStillDie(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "queue")
	for i := range 3 {
		q, _ := newQueue(t, local.Options{Root: root, MaxAttempts: 3})
		if i == 0 {
			enqueue(t, q, job("poison"))
		}
		receive(t, q, 1) // "crash" without acknowledging
		if err := q.Close(); err != nil {
			t.Fatal(err)
		}
	}

	final, _ := newQueue(t, local.Options{Root: root, MaxAttempts: 3})
	if got := receive(t, final, 10); len(got) != 0 {
		t.Fatalf("Receive = %v, want nothing: the job should be dead-lettered by now", ids(got))
	}
	dead, err := final.DeadJobs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(dead) != 1 || dead[0].Job.ID != "poison" {
		t.Fatalf("DeadJobs = %+v, want the poison job", dead)
	}
}

func TestRestart_deletedJobsDoNotComeBack(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "queue")
	first, _ := newQueue(t, local.Options{Root: root})
	enqueue(t, first, job("done"), job("pending"))
	msgs := receive(t, first, 1)
	if err := first.Delete(t.Context(), msgs[0]); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, _ := newQueue(t, local.Options{Root: root})
	if got := ids(receive(t, second, 10)); !cmp.Equal([]string{"pending"}, got) {
		t.Fatalf("after restart Receive = %v, want [pending]", got)
	}
}

// A poison spool file must not wedge startup for good.
func TestRestart_corruptSpoolFileIsQuarantinedNotFatal(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "queue")
	first, _ := newQueue(t, local.Options{Root: root})
	enqueue(t, first, job("good"))
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "jobs", "00000000000000009999-deadbeef.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	second, _ := newQueue(t, local.Options{Root: root})
	if got := ids(receive(t, second, 10)); !cmp.Equal([]string{"good"}, got) {
		t.Fatalf("Receive = %v, want [good]", got)
	}
	assertSpoolFileCount(t, second, "dead", 1)
	if got := second.Stats().Dead; got != 1 {
		t.Fatalf("Stats().Dead = %d, want 1", got)
	}
}

func TestRestart_ignoresAbandonedTempFiles(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "queue")
	first, _ := newQueue(t, local.Options{Root: root})
	enqueue(t, first, job("good"))
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "jobs", "00000000000000000009-abc.json.XYZ.tmp"), []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}

	second, _ := newQueue(t, local.Options{Root: root})
	if got := ids(receive(t, second, 10)); !cmp.Equal([]string{"good"}, got) {
		t.Fatalf("Receive = %v, want [good]: a temp file was treated as a job", got)
	}
	if got := second.Stats().Dead; got != 0 {
		t.Fatalf("Stats().Dead = %d, want 0: a temp file is not a dead letter", got)
	}
}

func TestStats(t *testing.T) {
	t.Parallel()

	q, clk := newQueue(t, local.Options{VisibilityTimeout: 30 * time.Second})
	enqueue(t, q, job("a"), job("b"), job("c"))

	if got, want := q.Stats(), (local.Stats{Pending: 3}); got != want {
		t.Fatalf("Stats after enqueue = %+v, want %+v", got, want)
	}

	msgs := receive(t, q, 2)
	if got, want := q.Stats(), (local.Stats{Pending: 1, Leased: 2}); got != want {
		t.Fatalf("Stats after receive = %+v, want %+v", got, want)
	}

	if err := q.Delete(t.Context(), msgs[0]); err != nil {
		t.Fatal(err)
	}
	if got, want := q.Stats(), (local.Stats{Pending: 1, Leased: 1}); got != want {
		t.Fatalf("Stats after delete = %+v, want %+v", got, want)
	}

	// An expired lease counts as pending, because that is what Receive sees.
	clk.Advance(31 * time.Second)
	if got, want := q.Stats(), (local.Stats{Pending: 2}); got != want {
		t.Fatalf("Stats after lease expiry = %+v, want %+v", got, want)
	}
}

func TestDeadJobs_emptyByDefault(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	got, err := q.DeadJobs(t.Context())
	if err != nil {
		t.Fatalf("DeadJobs = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("DeadJobs = %+v, want empty", got)
	}
}

func TestClose_makesFurtherUseAnError(t *testing.T) {
	t.Parallel()

	q, err := local.New(local.Options{Root: filepath.Join(t.TempDir(), "queue"), Clock: clock.NewFake(epoch)})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if err := q.Close(); err != nil {
		t.Fatalf("second Close = %v, want nil", err)
	}

	ctx := t.Context()
	if err := q.Enqueue(ctx, []core.Job{job("a")}); !errors.Is(err, local.ErrClosed) {
		t.Errorf("Enqueue after Close = %v, want ErrClosed", err)
	}
	if _, err := q.Receive(ctx, 1); !errors.Is(err, local.ErrClosed) {
		t.Errorf("Receive after Close = %v, want ErrClosed", err)
	}
	if err := q.Delete(ctx, core.Message{Handle: "h"}); !errors.Is(err, local.ErrClosed) {
		t.Errorf("Delete after Close = %v, want ErrClosed", err)
	}
	if err := q.Extend(ctx, core.Message{Handle: "h"}, time.Second); !errors.Is(err, local.ErrClosed) {
		t.Errorf("Extend after Close = %v, want ErrClosed", err)
	}
}

func TestCancelledContextIsRefused(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := q.Enqueue(ctx, []core.Job{job("a")}); !errors.Is(err, context.Canceled) {
		t.Errorf("Enqueue = %v, want context.Canceled", err)
	}
	if _, err := q.Receive(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("Receive = %v, want context.Canceled", err)
	}
	if err := q.Delete(ctx, core.Message{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Delete = %v, want context.Canceled", err)
	}
	if err := q.Extend(ctx, core.Message{}, time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("Extend = %v, want context.Canceled", err)
	}
}

// The core property under concurrency: with many workers pulling from one
// queue, every job is processed exactly once and no two workers hold the same
// job at the same time.
func TestConcurrent_everyJobIsDeliveredToExactlyOneWorker(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{VisibilityTimeout: time.Hour})

	const (
		jobCount = 200
		workers  = 8
	)
	jobs := make([]core.Job, jobCount)
	for i := range jobs {
		jobs[i] = job(fmt.Sprintf("job-%03d", i))
	}
	enqueue(t, q, jobs...)

	var (
		mu        sync.Mutex
		processed []string
		wg        sync.WaitGroup
		start     = make(chan struct{})
	)
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			<-start
			for {
				msgs, err := q.Receive(t.Context(), 3)
				if err != nil {
					t.Errorf("Receive = %v", err)
					return
				}
				if len(msgs) == 0 {
					return
				}
				for _, m := range msgs {
					if err := q.Delete(t.Context(), m); err != nil {
						t.Errorf("Delete = %v", err)
						return
					}
					mu.Lock()
					processed = append(processed, m.Job.ID)
					mu.Unlock()
				}
			}
		}()
	}
	close(start)
	wg.Wait()

	sort.Strings(processed)
	want := make([]string, jobCount)
	for i := range want {
		want[i] = fmt.Sprintf("job-%03d", i)
	}
	if diff := cmp.Diff(want, processed); diff != "" {
		t.Fatalf("jobs were not processed exactly once (-want +got):\n%s", diff)
	}
	if got := q.Stats(); got != (local.Stats{}) {
		t.Fatalf("Stats = %+v, want an empty spool", got)
	}
}

func TestConcurrent_mixedOperationsAreRaceFree(t *testing.T) {
	t.Parallel()

	q, _ := newQueue(t, local.Options{VisibilityTimeout: time.Hour})

	var wg sync.WaitGroup
	wg.Add(16)
	for i := range 4 {
		go func() {
			defer wg.Done()
			for j := range 25 {
				if err := q.Enqueue(t.Context(), []core.Job{job(fmt.Sprintf("p%d-%d", i, j))}); err != nil {
					t.Errorf("Enqueue = %v", err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 25 {
				msgs, err := q.Receive(t.Context(), 2)
				if err != nil {
					t.Errorf("Receive = %v", err)
					return
				}
				for _, m := range msgs {
					if err := q.Extend(t.Context(), m, time.Minute); err != nil {
						t.Errorf("Extend = %v", err)
						return
					}
					if err := q.Delete(t.Context(), m); err != nil {
						t.Errorf("Delete = %v", err)
						return
					}
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 25 {
				q.Stats()
			}
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				if _, err := q.DeadJobs(t.Context()); err != nil {
					t.Errorf("DeadJobs = %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// assertSpoolFileCount counts the .json files in a spool subdirectory.
func assertSpoolFileCount(t *testing.T, q *local.Queue, dir string, want int) {
	t.Helper()

	entries, err := os.ReadDir(filepath.Join(q.Path(), dir))
	if err != nil {
		t.Fatalf("ReadDir(%s) = %v", dir, err)
	}
	var got int
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".json" {
			got++
		}
	}
	if got != want {
		t.Fatalf("%s/ holds %d job files, want %d", dir, got, want)
	}
}
