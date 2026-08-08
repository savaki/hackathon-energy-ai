package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
	"github.com/matt/energy-crawler/internal/logging"
	queuesqs "github.com/matt/energy-crawler/internal/queue/sqs"
	"github.com/matt/energy-crawler/internal/registry"
	stores3 "github.com/matt/energy-crawler/internal/store/s3"
)

// --- test doubles -----------------------------------------------------------

// stubCrawler is a core.Crawler whose behaviour each test dictates.
type stubCrawler struct {
	name string
	// handle is called for every job. Nil means "succeed with an empty Result".
	handle func(ctx context.Context, job core.Job) (core.Result, error)

	mu   sync.Mutex
	seen []core.Job
}

func (c *stubCrawler) Name() string { return c.name }

func (c *stubCrawler) Handle(ctx context.Context, job core.Job, _ core.Deps) (core.Result, error) {
	c.mu.Lock()
	c.seen = append(c.seen, job)
	c.mu.Unlock()
	if c.handle == nil {
		return core.Result{}, nil
	}
	return c.handle(ctx, job)
}

func (c *stubCrawler) Seeds() []core.Job { return nil }

func (c *stubCrawler) handled() []core.Job {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]core.Job(nil), c.seen...)
}

// recordingQueue captures everything the handler enqueues.
type recordingQueue struct {
	mu   sync.Mutex
	jobs []core.Job
	err  error
}

func (q *recordingQueue) Enqueue(_ context.Context, jobs []core.Job) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	q.jobs = append(q.jobs, jobs...)
	return nil
}

func (q *recordingQueue) Receive(context.Context, int) ([]core.Message, error) { return nil, nil }
func (q *recordingQueue) Delete(context.Context, core.Message) error           { return nil }
func (q *recordingQueue) Extend(context.Context, core.Message, time.Duration) error {
	return nil
}

func (q *recordingQueue) enqueued() []core.Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]core.Job(nil), q.jobs...)
}

// --- helpers ----------------------------------------------------------------

var handlerBaseTime = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

type harness struct {
	handler *Handler
	queue   *recordingQueue
	reg     *registry.Registry
	clk     *clock.Fake
}

func newHarness(t *testing.T, crawlers ...core.Crawler) *harness {
	t.Helper()
	reg := registry.New()
	for _, c := range crawlers {
		reg.Register(c)
	}
	q := &recordingQueue{}
	clk := clock.NewFake(handlerBaseTime)
	h, err := NewHandler(Deps{
		Registry:       reg,
		Queue:          q,
		Clock:          clk,
		Log:            logging.Discard(),
		DeadlineMargin: 20 * time.Second,
		MaxRequeues:    DefaultMaxRequeues,
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	return &harness{handler: h, queue: q, reg: reg, clk: clk}
}

// record builds an SQS message carrying job.
func record(t *testing.T, id string, job core.Job, receiveCount int) events.SQSMessage {
	t.Helper()
	b, err := json.Marshal(job)
	if err != nil {
		t.Fatalf("marshal job: %v", err)
	}
	return events.SQSMessage{
		MessageId:  id,
		Body:       string(b),
		Attributes: map[string]string{"ApproximateReceiveCount": strconv.Itoa(receiveCount)},
	}
}

func failureIDs(resp events.SQSEventResponse) []string {
	ids := make([]string, 0, len(resp.BatchItemFailures))
	for _, f := range resp.BatchItemFailures {
		ids = append(ids, f.ItemIdentifier)
	}
	return ids
}

func sameIDs(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// --- tests ------------------------------------------------------------------

func TestNewHandler_missingDependenciesAreRejected(t *testing.T) {
	t.Parallel()
	full := Deps{
		Registry: registry.New(),
		Queue:    &recordingQueue{},
		Clock:    clock.NewFake(handlerBaseTime),
		Log:      logging.Discard(),
	}
	tests := []struct {
		name string
		mut  func(*Deps)
	}{
		{"no registry", func(d *Deps) { d.Registry = nil }},
		{"no queue", func(d *Deps) { d.Queue = nil }},
		{"no clock", func(d *Deps) { d.Clock = nil }},
		{"no log", func(d *Deps) { d.Log = nil }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := full
			tc.mut(&d)
			if _, err := NewHandler(d); err == nil {
				t.Fatalf("NewHandler should have rejected %s", tc.name)
			}
		})
	}
}

func TestHandle_emptyBatchIsANoOp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	resp, err := h.handler.Handle(context.Background(), events.SQSEvent{})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(resp.BatchItemFailures) != 0 {
		t.Fatalf("BatchItemFailures = %v, want none", resp.BatchItemFailures)
	}
}

// The headline requirement: one failure in a batch must not redeliver the
// successes alongside it.
func TestHandle_mixedBatchReportsOnlyTheFailures(t *testing.T) {
	t.Parallel()
	boom := errors.New("origin returned 503")
	c := &stubCrawler{name: "ercot.gis", handle: func(_ context.Context, job core.Job) (core.Result, error) {
		if job.Params["fail"] == "true" {
			return core.Result{}, boom
		}
		return core.Result{RecordCount: 1}, nil
	}}
	h := newHarness(t, c)

	job := func(fail bool) core.Job {
		return core.Job{ID: fmt.Sprintf("j-%t", fail), Source: "ercot.gis", Kind: core.KindFetch,
			Params: map[string]string{"fail": strconv.FormatBool(fail)}}
	}
	event := events.SQSEvent{Records: []events.SQSMessage{
		record(t, "m1", job(false), 1),
		record(t, "m2", job(true), 1),
		record(t, "m3", job(false), 1),
		record(t, "m4", job(true), 1),
	}}

	resp, err := h.handler.Handle(context.Background(), event)
	if err != nil {
		t.Fatalf("Handle must not return an error; that would fail the whole batch: %v", err)
	}
	if got := failureIDs(resp); !sameIDs(got, "m2", "m4") {
		t.Fatalf("BatchItemFailures = %v, want [m2 m4]", got)
	}
	if n := len(c.handled()); n != 4 {
		t.Fatalf("crawler saw %d jobs, want 4 — every message must be attempted", n)
	}
}

// Parity checklist item 8, at the point it actually matters.
func TestHandle_mapsApproximateReceiveCountToJobAttempt(t *testing.T) {
	t.Parallel()
	c := &stubCrawler{name: "ercot.gis"}
	h := newHarness(t, c)

	event := events.SQSEvent{Records: []events.SQSMessage{
		record(t, "m1", core.Job{ID: "a", Source: "ercot.gis", Kind: core.KindFetch}, 1),
		record(t, "m2", core.Job{ID: "b", Source: "ercot.gis", Kind: core.KindFetch}, 4),
	}}
	// A message whose attribute is missing entirely.
	noAttrs := record(t, "m3", core.Job{ID: "c", Source: "ercot.gis", Kind: core.KindFetch}, 1)
	noAttrs.Attributes = nil
	event.Records = append(event.Records, noAttrs)

	if _, err := h.handler.Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	got := c.handled()
	want := []int{1, 4, 1}
	for i, w := range want {
		if got[i].Attempt != w {
			t.Fatalf("job %d Attempt = %d, want %d", i, got[i].Attempt, w)
		}
	}
}

// The explicit poison-message policy.
func TestHandle_unknownSourceIsDroppedNotRetried(t *testing.T) {
	t.Parallel()
	c := &stubCrawler{name: "ercot.gis"}
	h := newHarness(t, c)

	event := events.SQSEvent{Records: []events.SQSMessage{
		record(t, "poison", core.Job{ID: "x", Source: "nowhere.unknown", Kind: core.KindFetch}, 1),
		record(t, "good", core.Job{ID: "y", Source: "ercot.gis", Kind: core.KindFetch}, 1),
	}}
	resp, err := h.handler.Handle(context.Background(), event)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(resp.BatchItemFailures) != 0 {
		t.Fatalf("BatchItemFailures = %v; an unknown source must not be retried — it would loop until the redrive policy caught it",
			failureIDs(resp))
	}
	if n := len(c.handled()); n != 1 {
		t.Fatalf("the registered crawler ran %d times, want 1", n)
	}
}

func TestHandle_undecodableBodyIsDroppedNotRetried(t *testing.T) {
	t.Parallel()
	c := &stubCrawler{name: "ercot.gis"}
	h := newHarness(t, c)

	event := events.SQSEvent{Records: []events.SQSMessage{
		{MessageId: "garbage", Body: "{not json"},
		{MessageId: "nosource", Body: `{"kind":"fetch"}`},
		record(t, "good", core.Job{ID: "y", Source: "ercot.gis", Kind: core.KindFetch}, 1),
	}}
	resp, err := h.handler.Handle(context.Background(), event)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(resp.BatchItemFailures) != 0 {
		t.Fatalf("BatchItemFailures = %v; an undecodable body cannot become decodable", failureIDs(resp))
	}
}

func TestClassify(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want Disposition
	}{
		{"nil", nil, Succeeded},
		{"unknown source", ErrUnknownSource, Dropped},
		{"explicit permanent", fmt.Errorf("crawler gave up: %w", ErrPermanent), Dropped},
		{"invalid job", fmt.Errorf("wrapped: %w", queuesqs.ErrInvalidJob), Dropped},
		{"message too large", fmt.Errorf("wrapped: %w", queuesqs.ErrMessageTooLarge), Dropped},
		{"invalid object key", fmt.Errorf("wrapped: %w", stores3.ErrInvalidKey), Dropped},
		{"robots disallowed", fmt.Errorf("wrapped: %w", fetch.ErrRobotsDisallowed), Dropped},
		{"invalid request", fmt.Errorf("wrapped: %w", fetch.ErrInvalidRequest), Dropped},
		{"bad status", fmt.Errorf("wrapped: %w", fetch.ErrBadStatus), Retry},
		{"rate limited", fmt.Errorf("wrapped: %w", fetch.ErrRateLimited), Retry},
		{"polite wait exceeded", fmt.Errorf("wrapped: %w", fetch.ErrPoliteWaitExceeded), Retry},
		{"transport", fmt.Errorf("wrapped: %w", fetch.ErrTransport), Retry},
		{"deadline exceeded", context.DeadlineExceeded, Retry},
		{"cancelled", context.Canceled, Retry},
		{"object not found", fmt.Errorf("wrapped: %w", stores3.ErrNotFound), Retry},
		{"anything else", errors.New("who knows"), Retry},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Classify(tc.err); got != tc.want {
				t.Fatalf("Classify(%v) = %s, want %s", tc.err, got, tc.want)
			}
		})
	}
}

func TestDisposition_String(t *testing.T) {
	t.Parallel()
	for d, want := range map[Disposition]string{
		Succeeded: "succeeded", Retry: "retry", Dropped: "dropped", Disposition(99): "unknown",
	} {
		if got := d.String(); got != want {
			t.Fatalf("Disposition(%d).String() = %q, want %q", d, got, want)
		}
	}
}

func TestHandle_crawlerReportedPermanentFailureIsDropped(t *testing.T) {
	t.Parallel()
	c := &stubCrawler{name: "ercot.gis", handle: func(context.Context, core.Job) (core.Result, error) {
		return core.Result{}, fmt.Errorf("the report was withdrawn: %w", ErrPermanent)
	}}
	h := newHarness(t, c)

	resp, err := h.handler.Handle(context.Background(), events.SQSEvent{Records: []events.SQSMessage{
		record(t, "m1", core.Job{ID: "a", Source: "ercot.gis", Kind: core.KindFetch}, 1),
	}})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(resp.BatchItemFailures) != 0 {
		t.Fatalf("a permanent failure must not be retried, got %v", failureIDs(resp))
	}
}

func TestHandle_followOnJobsAreEnqueued(t *testing.T) {
	t.Parallel()
	next := []core.Job{
		{ID: "n1", Source: "ercot.gis", Kind: core.KindFetch},
		{ID: "n2", Source: "ercot.gis", Kind: core.KindFetch},
	}
	c := &stubCrawler{name: "ercot.gis", handle: func(context.Context, core.Job) (core.Result, error) {
		return core.Result{NextJobs: next}, nil
	}}
	h := newHarness(t, c)

	resp, err := h.handler.Handle(context.Background(), events.SQSEvent{Records: []events.SQSMessage{
		record(t, "m1", core.Job{ID: "a", Source: "ercot.gis", Kind: core.KindDiscover}, 1),
	}})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(resp.BatchItemFailures) != 0 {
		t.Fatalf("BatchItemFailures = %v, want none", failureIDs(resp))
	}
	if got := h.queue.enqueued(); len(got) != 2 {
		t.Fatalf("enqueued %d follow-on jobs, want 2", len(got))
	}
}

// A discovery fan-out that is lost silently loses a whole crawl, so a failed
// enqueue has to make the job retry.
func TestHandle_failureToEnqueueFollowOnJobsRetriesTheJob(t *testing.T) {
	t.Parallel()
	c := &stubCrawler{name: "ercot.gis", handle: func(context.Context, core.Job) (core.Result, error) {
		return core.Result{NextJobs: []core.Job{{ID: "n1", Source: "ercot.gis", Kind: core.KindFetch}}}, nil
	}}
	h := newHarness(t, c)
	h.queue.err = errors.New("throttled")

	resp, err := h.handler.Handle(context.Background(), events.SQSEvent{Records: []events.SQSMessage{
		record(t, "m1", core.Job{ID: "a", Source: "ercot.gis", Kind: core.KindDiscover}, 1),
	}})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := failureIDs(resp); !sameIDs(got, "m1") {
		t.Fatalf("BatchItemFailures = %v, want [m1]", got)
	}
}

// --- deadline awareness -----------------------------------------------------

func TestHandle_deadlineStopsTheBatchAndReEnqueuesTheRemainder(t *testing.T) {
	t.Parallel()
	clk := clock.NewFake(handlerBaseTime)
	// Each job consumes 30s of the fake clock, so the third one would start with
	// less than the 20s margin left.
	c := &stubCrawler{name: "ercot.gis", handle: func(context.Context, core.Job) (core.Result, error) {
		clk.Advance(30 * time.Second)
		return core.Result{}, nil
	}}
	reg := registry.New()
	reg.Register(c)
	q := &recordingQueue{}
	h, err := NewHandler(Deps{
		Registry: reg, Queue: q, Clock: clk, Log: logging.Discard(),
		DeadlineMargin: 20 * time.Second, MaxRequeues: DefaultMaxRequeues,
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	// A 90s invocation: job 1 starts at t+0 (90s left), job 2 at t+30 (60s left),
	// job 3 at t+60 (30s left), job 4 would start at t+90 (0s left) — but the
	// margin cuts it off after job 3.
	ctx, cancel := context.WithDeadline(context.Background(), handlerBaseTime.Add(90*time.Second))
	defer cancel()

	var recs []events.SQSMessage
	for i := 0; i < 5; i++ {
		recs = append(recs, record(t, fmt.Sprintf("m%d", i),
			core.Job{ID: fmt.Sprintf("j%d", i), Source: "ercot.gis", Kind: core.KindFetch}, 1))
	}
	resp, err := h.Handle(ctx, events.SQSEvent{Records: recs})
	if err != nil {
		t.Fatalf("Handle must return cleanly rather than being killed: %v", err)
	}

	ran := len(c.handled())
	if ran == 0 || ran == len(recs) {
		t.Fatalf("%d of %d jobs ran; the deadline should have stopped the batch part-way", ran, len(recs))
	}
	deferred := q.enqueued()
	if len(deferred) != len(recs)-ran {
		t.Fatalf("re-enqueued %d jobs, want %d (the ones that never started)", len(deferred), len(recs)-ran)
	}
	if len(resp.BatchItemFailures) != 0 {
		t.Fatalf("deferred work is re-enqueued and acknowledged, not reported as failed: %v", failureIDs(resp))
	}
	// Every deferred job carries a requeue counter of 1.
	for _, job := range deferred {
		if job.Params[RequeueParam] != "1" {
			t.Fatalf("deferred job %q has %s=%q, want \"1\"", job.Source, RequeueParam, job.Params[RequeueParam])
		}
	}
}

func TestHandle_noDeadlineMeansNoDeferral(t *testing.T) {
	t.Parallel()
	c := &stubCrawler{name: "ercot.gis"}
	h := newHarness(t, c)

	var recs []events.SQSMessage
	for i := 0; i < 4; i++ {
		recs = append(recs, record(t, fmt.Sprintf("m%d", i),
			core.Job{ID: fmt.Sprintf("j%d", i), Source: "ercot.gis", Kind: core.KindFetch}, 1))
	}
	// context.Background() has no deadline, as in a local rehearsal.
	if _, err := h.handler.Handle(context.Background(), events.SQSEvent{Records: recs}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if n := len(c.handled()); n != len(recs) {
		t.Fatalf("%d of %d jobs ran; with no deadline every one must", n, len(recs))
	}
	if n := len(h.queue.enqueued()); n != 0 {
		t.Fatalf("%d jobs were deferred with no deadline in play", n)
	}
}

// The per-job deadline is the invocation deadline minus the margin, so a crawler
// blocked on a slow origin is cancelled in time to be reported.
func TestHandle_jobContextDeadlineLeavesTheMargin(t *testing.T) {
	t.Parallel()
	var got time.Time
	c := &stubCrawler{name: "ercot.gis", handle: func(ctx context.Context, _ core.Job) (core.Result, error) {
		d, ok := ctx.Deadline()
		if !ok {
			return core.Result{}, errors.New("job context had no deadline")
		}
		got = d
		return core.Result{}, nil
	}}
	h := newHarness(t, c)

	invocationDeadline := handlerBaseTime.Add(5 * time.Minute)
	ctx, cancel := context.WithDeadline(context.Background(), invocationDeadline)
	defer cancel()

	if _, err := h.handler.Handle(ctx, events.SQSEvent{Records: []events.SQSMessage{
		record(t, "m1", core.Job{ID: "a", Source: "ercot.gis", Kind: core.KindFetch}, 1),
	}}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	want := invocationDeadline.Add(-20 * time.Second)
	if !got.Equal(want) {
		t.Fatalf("job deadline = %v, want %v (invocation deadline minus the margin)", got, want)
	}
}

func TestHandle_requeueBudgetExhaustedFallsBackToSQSRedelivery(t *testing.T) {
	t.Parallel()
	clk := clock.NewFake(handlerBaseTime)
	c := &stubCrawler{name: "ercot.gis"}
	reg := registry.New()
	reg.Register(c)
	q := &recordingQueue{}
	h, err := NewHandler(Deps{
		Registry: reg, Queue: q, Clock: clk, Log: logging.Discard(),
		DeadlineMargin: time.Minute, MaxRequeues: 2,
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	// Already out of time, so nothing starts and everything is deferred.
	ctx, cancel := context.WithDeadline(context.Background(), handlerBaseTime.Add(time.Second))
	defer cancel()

	fresh := core.Job{ID: "fresh", Source: "ercot.gis", Kind: core.KindFetch}
	spent := core.Job{ID: "spent", Source: "ercot.gis", Kind: core.KindFetch,
		Params: map[string]string{RequeueParam: "2"}}

	resp, err := h.Handle(ctx, events.SQSEvent{Records: []events.SQSMessage{
		record(t, "m-fresh", fresh, 1),
		record(t, "m-spent", spent, 1),
	}})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := failureIDs(resp); !sameIDs(got, "m-spent") {
		t.Fatalf("BatchItemFailures = %v, want [m-spent] — an exhausted budget must hand the job back to SQS so the redrive policy can retire it", got)
	}
	enq := q.enqueued()
	if len(enq) != 1 || enq[0].Params[RequeueParam] != "1" {
		t.Fatalf("enqueued = %+v, want only the fresh job with a counter of 1", enq)
	}
}

func TestHandle_deferralThatCannotEnqueueFallsBackToSQSRedelivery(t *testing.T) {
	t.Parallel()
	clk := clock.NewFake(handlerBaseTime)
	reg := registry.New()
	reg.Register(&stubCrawler{name: "ercot.gis"})
	q := &recordingQueue{err: errors.New("sqs is down")}
	h, err := NewHandler(Deps{
		Registry: reg, Queue: q, Clock: clk, Log: logging.Discard(),
		DeadlineMargin: time.Minute, MaxRequeues: DefaultMaxRequeues,
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), handlerBaseTime.Add(time.Second))
	defer cancel()

	resp, err := h.Handle(ctx, events.SQSEvent{Records: []events.SQSMessage{
		record(t, "m1", core.Job{ID: "a", Source: "ercot.gis", Kind: core.KindFetch}, 1),
		record(t, "m2", core.Job{ID: "b", Source: "ercot.gis", Kind: core.KindFetch}, 1),
	}})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := failureIDs(resp); !sameIDs(got, "m1", "m2") {
		t.Fatalf("BatchItemFailures = %v, want [m1 m2] — if the re-enqueue fails, SQS redelivery is the fallback", got)
	}
}

func TestHandle_deferralDropsUndecodableMessages(t *testing.T) {
	t.Parallel()
	clk := clock.NewFake(handlerBaseTime)
	reg := registry.New()
	reg.Register(&stubCrawler{name: "ercot.gis"})
	q := &recordingQueue{}
	h, err := NewHandler(Deps{
		Registry: reg, Queue: q, Clock: clk, Log: logging.Discard(),
		DeadlineMargin: time.Minute, MaxRequeues: DefaultMaxRequeues,
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), handlerBaseTime.Add(time.Second))
	defer cancel()

	resp, err := h.Handle(ctx, events.SQSEvent{Records: []events.SQSMessage{
		{MessageId: "garbage", Body: "{"},
		record(t, "m2", core.Job{ID: "b", Source: "ercot.gis", Kind: core.KindFetch}, 1),
	}})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(resp.BatchItemFailures) != 0 {
		t.Fatalf("BatchItemFailures = %v, want none", failureIDs(resp))
	}
	if got := q.enqueued(); len(got) != 1 || got[0].ID != "" {
		// The ID is cleared so the queue re-derives it: the params changed, so by
		// the deterministic-ID rule this is a different job.
		t.Fatalf("enqueued = %+v, want exactly the decodable job with a cleared ID", got)
	}
}

func TestRequeueCount(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		job  core.Job
		want int
	}{
		{"no params", core.Job{}, 0},
		{"absent", core.Job{Params: map[string]string{"other": "1"}}, 0},
		{"valid", core.Job{Params: map[string]string{RequeueParam: "3"}}, 3},
		{"not a number", core.Job{Params: map[string]string{RequeueParam: "many"}}, 0},
		{"negative", core.Job{Params: map[string]string{RequeueParam: "-2"}}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := requeueCount(tc.job); got != tc.want {
				t.Fatalf("requeueCount = %d, want %d", got, tc.want)
			}
		})
	}
}

// The caller's job must not be mutated: Job is a value but its Params map is
// shared.
func TestWithRequeueCount_doesNotMutateTheCallersParams(t *testing.T) {
	t.Parallel()
	original := core.Job{ID: "keep", Source: "a.b", Kind: core.KindFetch,
		Params: map[string]string{"page": "1"}}
	got := withRequeueCount(original, 2)

	if _, mutated := original.Params[RequeueParam]; mutated {
		t.Fatalf("the caller's params map was mutated: %v", original.Params)
	}
	if original.ID != "keep" {
		t.Fatalf("the caller's job was mutated")
	}
	if got.Params[RequeueParam] != "2" || got.Params["page"] != "1" {
		t.Fatalf("copy = %v, want the original params plus the counter", got.Params)
	}
	if got.ID != "" {
		t.Fatalf("ID = %q, want it cleared so the queue re-derives it from the new params", got.ID)
	}
}
