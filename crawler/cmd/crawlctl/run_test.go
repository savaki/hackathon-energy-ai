package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	queuelocal "github.com/matt/energy-crawler/internal/queue/local"
)

// testDrainTimeout bounds every drain in this file so a deadlock fails the test
// instead of hanging the suite.
const testDrainTimeout = 30 * time.Second

// drainFor runs drain with a timeout and a discarded stderr unless one is given.
func drainFor(t *testing.T, ctx context.Context, opts drainOptions) runReport {
	t.Helper()
	if opts.Grace == 0 {
		opts.Grace = time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, testDrainTimeout)
	defer cancel()

	report, err := drain(ctx, opts)
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if ctx.Err() != nil && !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("drain did not finish within %v", testDrainTimeout)
	}
	return report
}

func TestDrain_workerPoolDrainsTheWholeQueue(t *testing.T) {
	t.Parallel()

	const jobs = 25
	c := &fakeCrawler{name: "fake.a"}
	reg := newTestRegistry(t, c)
	q := newTestQueue(t, queuelocal.Options{})
	enqueueJobs(t, q, c.name, core.KindFetch, jobs)

	report := drainFor(t, context.Background(), drainOptions{
		Registry: reg, Queue: q, Selection: allowAll(t, reg), Workers: 4,
	})

	if report.Dispatched != jobs || report.Succeeded != jobs {
		t.Errorf("dispatched %d / succeeded %d, want %d each", report.Dispatched, report.Succeeded, jobs)
	}
	if report.Failed != 0 {
		t.Errorf("failed = %d, want 0: %+v", report.Failed, report.Failures)
	}
	if s := q.Stats(); s.Pending != 0 || s.Leased != 0 {
		t.Errorf("queue after drain = %+v, want empty", s)
	}
	if len(c.handled()) != jobs {
		t.Errorf("crawler saw %d jobs, want %d", len(c.handled()), jobs)
	}
}

// A pool of one is a pool; a pool of four must actually overlap, or --workers
// is decoration. The barrier makes that deterministic rather than timing-based.
func TestDrain_workersRunConcurrently(t *testing.T) {
	t.Parallel()

	const workers = 4
	var (
		arrived  = make(chan struct{}, workers)
		released = make(chan struct{})
		once     sync.Once
	)
	c := &fakeCrawler{
		name: "fake.concurrent",
		handle: func(ctx context.Context, _ core.Job) (core.Result, error) {
			arrived <- struct{}{}
			if len(arrived) == workers {
				once.Do(func() { close(released) })
			}
			select {
			case <-released:
				return core.Result{}, nil
			case <-ctx.Done():
				return core.Result{}, ctx.Err()
			case <-time.After(testDrainTimeout):
				return core.Result{}, errors.New("workers never overlapped")
			}
		},
	}
	reg := newTestRegistry(t, c)
	q := newTestQueue(t, queuelocal.Options{})
	enqueueJobs(t, q, c.name, core.KindFetch, workers)

	report := drainFor(t, context.Background(), drainOptions{
		Registry: reg, Queue: q, Selection: allowAll(t, reg), Workers: workers,
	})
	if report.Succeeded != workers {
		t.Fatalf("succeeded = %d, want %d (the barrier proves overlap; a failure here means "+
			"the pool ran serially)", report.Succeeded, workers)
	}
}

func TestDrain_followOnJobsAreDrainedToo(t *testing.T) {
	t.Parallel()

	c := &fakeCrawler{name: "fake.fanout"}
	c.handle = func(_ context.Context, job core.Job) (core.Result, error) {
		if job.Kind != core.KindDiscover {
			return core.Result{RecordCount: 2}, nil
		}
		next := make([]core.Job, 3)
		for i := range next {
			next[i] = core.Job{
				Source: c.name, Kind: core.KindFetch,
				Params: map[string]string{"i": string(rune('0' + i))},
			}
			next[i].ID = queuelocal.DeriveID(next[i])
		}
		return core.Result{NextJobs: next}, nil
	}
	reg := newTestRegistry(t, c)
	q := newTestQueue(t, queuelocal.Options{})
	enqueueJobs(t, q, c.name, core.KindDiscover, 1)

	report := drainFor(t, context.Background(), drainOptions{
		Registry: reg, Queue: q, Selection: allowAll(t, reg), Workers: 2,
	})

	if report.Dispatched != 4 {
		t.Errorf("dispatched = %d, want 4 (one discover plus its three fetches)", report.Dispatched)
	}
	if report.Enqueued != 3 {
		t.Errorf("enqueued = %d, want 3", report.Enqueued)
	}
	if report.Records != 6 {
		t.Errorf("records = %d, want 6", report.Records)
	}
	if s := q.Stats(); s.Pending != 0 || s.Leased != 0 {
		t.Errorf("queue after drain = %+v, want empty", s)
	}
}

func TestDrain_maxJobsStopsTheRunAndLeavesTheRestQueued(t *testing.T) {
	t.Parallel()

	const total, limit = 10, 3
	c := &fakeCrawler{name: "fake.limited"}
	reg := newTestRegistry(t, c)
	q := newTestQueue(t, queuelocal.Options{})
	enqueueJobs(t, q, c.name, core.KindFetch, total)

	report := drainFor(t, context.Background(), drainOptions{
		Registry: reg, Queue: q, Selection: allowAll(t, reg), Workers: 2, MaxJobs: limit,
	})

	if report.Dispatched != limit {
		t.Errorf("dispatched = %d, want exactly %d", report.Dispatched, limit)
	}
	if !report.LimitReached {
		t.Error("LimitReached = false, want true")
	}
	// Everything not run must be back in the queue immediately, not stranded
	// under a lease until the visibility timeout expires.
	if s := q.Stats(); s.Pending != total-limit || s.Leased != 0 {
		t.Errorf("queue after drain = %+v, want pending=%d leased=0", s, total-limit)
	}
}

func TestDrain_jobsForAnExcludedSourceAreHeldReportedAndReturned(t *testing.T) {
	t.Parallel()

	wanted := &fakeCrawler{name: "fake.wanted"}
	other := &fakeCrawler{name: "fake.other"}
	reg := newTestRegistry(t, wanted, other)
	q := newTestQueue(t, queuelocal.Options{})
	enqueueJobs(t, q, other.name, core.KindFetch, 4)
	enqueueJobs(t, q, wanted.name, core.KindFetch, 2)

	sel, err := selectSources(reg, sourceSelection{Source: wanted.name})
	if err != nil {
		t.Fatalf("selectSources: %v", err)
	}
	var stderr bytes.Buffer
	report := drainFor(t, context.Background(), drainOptions{
		Registry: reg, Queue: q, Selection: sel, Workers: 2, Stderr: &stderr,
	})

	if report.Dispatched != 2 {
		t.Errorf("dispatched = %d, want 2 (only the selected source)", report.Dispatched)
	}
	if len(other.handled()) != 0 {
		t.Errorf("the excluded source ran %d job(s), want 0", len(other.handled()))
	}
	if report.Held != 4 {
		t.Errorf("held = %d, want 4", report.Held)
	}
	// Held work must be visible again straight away, or a second run with a
	// different --source would appear to have nothing to do.
	if s := q.Stats(); s.Pending != 4 || s.Leased != 0 {
		t.Errorf("queue after drain = %+v, want pending=4 leased=0", s)
	}
	if !strings.Contains(stderr.String(), other.name) {
		t.Errorf("stderr %q does not mention the jobs left behind; a silent skip is "+
			"indistinguishable from an empty queue", stderr.String())
	}
}

func TestDrain_unknownSourceIsHeldNotSilentlyDropped(t *testing.T) {
	t.Parallel()

	known := &fakeCrawler{name: "fake.known"}
	reg := newTestRegistry(t, known)
	q := newTestQueue(t, queuelocal.Options{})
	enqueueJobs(t, q, "fake.ghost", core.KindFetch, 2)

	var stderr bytes.Buffer
	report := drainFor(t, context.Background(), drainOptions{
		Registry: reg, Queue: q, Selection: allowAll(t, reg), Workers: 2, Stderr: &stderr,
	})

	if report.Dispatched != 0 {
		t.Errorf("dispatched = %d, want 0", report.Dispatched)
	}
	if report.Held != 2 {
		t.Errorf("held = %d, want 2", report.Held)
	}
	if !strings.Contains(stderr.String(), "no crawler is registered") {
		t.Errorf("stderr %q does not explain that the source is unregistered", stderr.String())
	}
	if s := q.Stats(); s.Pending != 2 {
		t.Errorf("queue after drain = %+v, want the jobs back as pending", s)
	}
}

func TestDrain_failedJobIsNotAcknowledgedAndStaysInTheQueue(t *testing.T) {
	t.Parallel()

	c := &fakeCrawler{
		name: "fake.broken",
		handle: func(context.Context, core.Job) (core.Result, error) {
			return core.Result{}, errors.New("boom")
		},
	}
	reg := newTestRegistry(t, c)
	// A generous visibility timeout keeps the failed job invisible for the rest
	// of this run, so the test observes one failure rather than a retry storm.
	q := newTestQueue(t, queuelocal.Options{VisibilityTimeout: time.Minute})
	enqueueJobs(t, q, c.name, core.KindFetch, 1)

	report := drainFor(t, context.Background(), drainOptions{
		Registry: reg, Queue: q, Selection: allowAll(t, reg), Workers: 1,
	})

	if report.Failed != 1 || report.Succeeded != 0 {
		t.Errorf("failed = %d, succeeded = %d, want 1 and 0", report.Failed, report.Succeeded)
	}
	if len(report.Failures) != 1 || !strings.Contains(report.Failures[0].Error, "boom") {
		t.Errorf("Failures = %+v, want the underlying error named", report.Failures)
	}
	// Still leased, not deleted: the lease will lapse and the queue will
	// redeliver, which is the same at-least-once behaviour SQS gives Lambda.
	if s := q.Stats(); s.Leased != 1 {
		t.Errorf("queue after drain = %+v, want the failed job still leased (never acknowledged)", s)
	}
}

func TestDrain_notModifiedIsCountedAsASuccess(t *testing.T) {
	t.Parallel()

	c := &fakeCrawler{
		name: "fake.unchanged",
		handle: func(context.Context, core.Job) (core.Result, error) {
			return core.Result{NotModified: true}, nil
		},
	}
	reg := newTestRegistry(t, c)
	q := newTestQueue(t, queuelocal.Options{})
	enqueueJobs(t, q, c.name, core.KindFetch, 3)

	report := drainFor(t, context.Background(), drainOptions{
		Registry: reg, Queue: q, Selection: allowAll(t, reg), Workers: 2,
	})
	if report.Succeeded != 3 || report.NotModified != 3 || report.Failed != 0 {
		t.Errorf("report = %+v, want 3 succeeded and 3 not-modified", report)
	}
}

// Shutdown: the dispatcher stops leasing, the job already running finishes and
// is acknowledged, and everything untouched stays queued.
func TestDrain_shutdownLetsInFlightWorkFinishAndLeavesTheRestQueued(t *testing.T) {
	t.Parallel()

	const total = 6
	var (
		started  = make(chan struct{})
		release  = make(chan struct{})
		once     sync.Once
		finished atomic.Int32
	)
	c := &fakeCrawler{
		name: "fake.slow",
		handle: func(ctx context.Context, _ core.Job) (core.Result, error) {
			once.Do(func() { close(started) })
			select {
			case <-release:
			case <-time.After(testDrainTimeout):
				return core.Result{}, errors.New("release never came")
			}
			// The job's own context must NOT be cancelled by the interrupt:
			// abandoning a fetch that already hit a government site is exactly
			// what the grace period exists to prevent.
			if ctx.Err() != nil {
				return core.Result{}, errors.New("job context was cancelled during the grace period")
			}
			finished.Add(1)
			return core.Result{}, nil
		},
	}
	reg := newTestRegistry(t, c)
	q := newTestQueue(t, queuelocal.Options{VisibilityTimeout: time.Minute})
	enqueueJobs(t, q, c.name, core.KindFetch, total)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan runReport, 1)
	go func() {
		r, err := drain(ctx, drainOptions{
			Registry: reg, Queue: q, Selection: allowAll(t, reg),
			Workers: 1, Grace: testDrainTimeout,
		})
		if err != nil {
			t.Errorf("drain: %v", err)
		}
		done <- r
	}()

	<-started // one job is in flight
	cancel()  // the interrupt
	close(release)

	var report runReport
	select {
	case report = <-done:
	case <-time.After(testDrainTimeout):
		t.Fatal("drain did not return after the interrupt")
	}
	cancel()

	if !report.Interrupted {
		t.Error("Interrupted = false, want true")
	}
	if finished.Load() < 1 {
		t.Fatal("the in-flight job did not finish; shutdown must let it complete, not kill it")
	}
	if report.Succeeded < 1 {
		t.Errorf("succeeded = %d, want at least the in-flight job", report.Succeeded)
	}
	if report.Dispatched >= total {
		t.Errorf("dispatched = %d of %d; shutdown must stop the dispatcher accepting new work",
			report.Dispatched, total)
	}
	// Whatever did not run must still be there for the next run.
	if s := q.Stats(); s.Pending+s.Leased != total-report.Succeeded {
		t.Errorf("queue after interrupt = %+v; %d job(s) succeeded, so %d should remain",
			s, report.Succeeded, total-report.Succeeded)
	}
}

// A job that ignores the grace period must not hold the process open forever.
func TestDrain_graceExpiryCancelsAWedgedJob(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	var once sync.Once
	c := &fakeCrawler{
		name: "fake.wedged",
		handle: func(ctx context.Context, _ core.Job) (core.Result, error) {
			once.Do(func() { close(started) })
			<-ctx.Done() // only the grace-period cancellation frees this
			return core.Result{}, ctx.Err()
		},
	}
	reg := newTestRegistry(t, c)
	q := newTestQueue(t, queuelocal.Options{VisibilityTimeout: time.Minute})
	enqueueJobs(t, q, c.name, core.KindFetch, 1)

	ctx, cancel := context.WithCancel(context.Background())
	var stderr bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := drain(ctx, drainOptions{
			Registry: reg, Queue: q, Selection: allowAll(t, reg),
			Workers: 1, Grace: 10 * time.Millisecond, Stderr: &stderr,
		}); err != nil {
			t.Errorf("drain: %v", err)
		}
	}()

	<-started
	cancel()

	select {
	case <-done:
	case <-time.After(testDrainTimeout):
		t.Fatal("drain did not return after the grace period elapsed")
	}
	if !strings.Contains(stderr.String(), "grace period") {
		t.Errorf("stderr %q does not report that the grace period elapsed", stderr.String())
	}
}

func TestDrain_onShutdownHookRunsExactlyOnce(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	started := make(chan struct{})
	var once sync.Once
	c := &fakeCrawler{
		name: "fake.hook",
		handle: func(ctx context.Context, _ core.Job) (core.Result, error) {
			once.Do(func() { close(started) })
			<-ctx.Done()
			return core.Result{}, ctx.Err()
		},
	}
	reg := newTestRegistry(t, c)
	q := newTestQueue(t, queuelocal.Options{VisibilityTimeout: time.Minute})
	enqueueJobs(t, q, c.name, core.KindFetch, 2)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = drain(ctx, drainOptions{
			Registry: reg, Queue: q, Selection: allowAll(t, reg), Workers: 1,
			Grace:      10 * time.Millisecond,
			OnShutdown: func() { calls.Add(1) },
		})
	}()
	<-started
	cancel()
	<-done

	if got := calls.Load(); got != 1 {
		t.Errorf("OnShutdown called %d times, want exactly 1", got)
	}
}

// A drain that is never interrupted must not fire the shutdown path at all.
func TestDrain_cleanDrainDoesNotReportAnInterrupt(t *testing.T) {
	t.Parallel()

	var hookCalls atomic.Int32
	c := &fakeCrawler{name: "fake.clean"}
	reg := newTestRegistry(t, c)
	q := newTestQueue(t, queuelocal.Options{})
	enqueueJobs(t, q, c.name, core.KindFetch, 3)

	report := drainFor(t, context.Background(), drainOptions{
		Registry: reg, Queue: q, Selection: allowAll(t, reg), Workers: 2,
		OnShutdown: func() { hookCalls.Add(1) },
	})
	if report.Interrupted || report.LimitReached {
		t.Errorf("report = %+v, want a clean drain", report)
	}
	if hookCalls.Load() != 0 {
		t.Errorf("OnShutdown fired %d times on a clean drain, want 0", hookCalls.Load())
	}
}

// The wiring the CLI depends on: a real SIGINT must cancel the context `run`
// drains under. signal.NotifyContext takes the signal over, so the process is
// not killed by it.
func TestSIGINT_cancelsTheProcessContext(t *testing.T) {
	// Not parallel: it manipulates process-wide signal disposition.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := syscall.Kill(syscall.Getpid(), syscall.SIGINT); err != nil {
		t.Fatalf("raise SIGINT: %v", err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("SIGINT did not cancel the context; `run` would not shut down gracefully")
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Errorf("ctx.Err() = %v, want context.Canceled", ctx.Err())
	}
}

func TestDrain_rejectsAnUnusableConfiguration(t *testing.T) {
	t.Parallel()

	reg := newTestRegistry(t, &fakeCrawler{name: "fake.x"})
	q := newTestQueue(t, queuelocal.Options{})

	tests := []struct {
		name string
		opts drainOptions
	}{
		{"no workers", drainOptions{Registry: reg, Queue: q, Workers: 0}},
		{"negative workers", drainOptions{Registry: reg, Queue: q, Workers: -1}},
		{"no queue", drainOptions{Registry: reg, Workers: 1}},
		{"no registry", drainOptions{Queue: q, Workers: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := drain(context.Background(), tt.opts); err == nil {
				t.Error("drain = nil error, want one")
			}
		})
	}
}
