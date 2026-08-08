package sqs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	awssqs "github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/matt/energy-crawler/internal/core"
	queuelocal "github.com/matt/energy-crawler/internal/queue/local"
)

const testQueueURL = "https://sqs.us-east-1.amazonaws.com/123456789012/energy-crawler-ercot"

var testClock = fixedClock{t: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}

func newTestQueue(t *testing.T, f *fakeAPI, mut ...func(*Options)) *Queue {
	t.Helper()
	opts := Options{Client: f, QueueURL: testQueueURL, Clock: testClock}
	for _, m := range mut {
		m(&opts)
	}
	q, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return q
}

func jobs(n int) []core.Job {
	out := make([]core.Job, n)
	for i := range out {
		out[i] = core.Job{
			Source: "ercot.gis",
			Kind:   core.KindFetch,
			Params: map[string]string{"n": string(rune('a' + i%26))},
		}
	}
	return out
}

func TestNew_missingConfiguration_isRejectedAtConstruction(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts Options
		want error
	}{
		{"nil client", Options{QueueURL: testQueueURL}, ErrNoClient},
		{"empty url", Options{Client: &fakeAPI{}}, ErrNoQueueURL},
		{"blank url", Options{Client: &fakeAPI{}, QueueURL: "   "}, ErrNoQueueURL},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := New(tc.opts); !errors.Is(err, tc.want) {
				t.Fatalf("New() error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestEnqueue_splitsAtTenMessagesPerBatch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		count int
		want  []int
	}{
		{"empty", 0, nil},
		{"one", 1, []int{1}},
		{"exactly one batch", 10, []int{10}},
		{"one over", 11, []int{10, 1}},
		{"three batches", 25, []int{10, 10, 5}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeAPI{}
			q := newTestQueue(t, f)
			if err := q.Enqueue(context.Background(), jobs(tc.count)); err != nil {
				t.Fatalf("Enqueue: %v", err)
			}
			got := f.batchSizes()
			if len(got) != len(tc.want) {
				t.Fatalf("batch sizes = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("batch sizes = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// A batch must respect the 256 KiB total-payload cap even when it has room for
// more entries. This exercises the real constant, not a lowered test cap.
func TestEnqueue_splitsAtTheRealPayloadCap(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{}
	q := newTestQueue(t, f)

	// Three jobs of ~100 KiB each: 10 entries would fit by count, but only two
	// fit within 256 KiB.
	blob := strings.Repeat("x", 100*1024)
	var js []core.Job
	for i := 0; i < 3; i++ {
		js = append(js, core.Job{
			Source: "ercot.gis",
			Kind:   core.KindParse,
			Params: map[string]string{"blob": blob, "i": string(rune('a' + i))},
		})
	}
	if err := q.Enqueue(context.Background(), js); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	sizes := f.batchSizes()
	if len(sizes) != 2 || sizes[0] != 2 || sizes[1] != 1 {
		t.Fatalf("batch sizes = %v, want [2 1]", sizes)
	}
	for i, n := range f.batchBytes() {
		if n > MaxMessageBytes {
			t.Fatalf("batch %d carried %d bytes, over the %d limit", i, n, MaxMessageBytes)
		}
	}
}

// The same splitting logic, driven through the lowered cap so the boundary is
// exact and cheap to assert.
func TestEnqueue_splitsAtConfiguredPayloadCap(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{}
	q := newTestQueue(t, f, func(o *Options) { o.MaxPayloadBytes = 400 })

	if err := q.Enqueue(context.Background(), jobs(6)); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if len(f.batchSizes()) < 2 {
		t.Fatalf("expected the 400-byte cap to force more than one batch, got %v", f.batchSizes())
	}
	for i, n := range f.batchBytes() {
		if n > 400 {
			t.Fatalf("batch %d carried %d bytes, over the configured 400-byte cap", i, n)
		}
	}
}

func TestEnqueue_optionsCannotRaiseThePayloadCapAboveTheServiceLimit(t *testing.T) {
	t.Parallel()
	q := newTestQueue(t, &fakeAPI{}, func(o *Options) { o.MaxPayloadBytes = 10 * MaxMessageBytes })
	if q.maxPayload != MaxMessageBytes {
		t.Fatalf("maxPayload = %d, want %d", q.maxPayload, MaxMessageBytes)
	}
}

func TestEnqueue_oversizedJobIsRejectedBeforeAnythingIsSent(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{}
	q := newTestQueue(t, f)

	js := []core.Job{
		{Source: "ercot.gis", Kind: core.KindFetch, ID: "small"},
		{Source: "ercot.gis", Kind: core.KindParse, ID: "huge",
			Params: map[string]string{"blob": strings.Repeat("x", MaxMessageBytes+1)}},
	}
	err := q.Enqueue(context.Background(), js)
	if !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("Enqueue error = %v, want ErrMessageTooLarge", err)
	}
	if !strings.Contains(err.Error(), "huge") {
		t.Fatalf("error should name the offending job, got %q", err)
	}
	if len(f.sendCalls) != 0 {
		t.Fatalf("nothing should have been sent, got %d calls", len(f.sendCalls))
	}
}

func TestEnqueue_invalidJobIsRejectedBeforeAnythingIsSent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		job  core.Job
	}{
		{"no source", core.Job{Kind: core.KindFetch}},
		{"no kind", core.Job{Source: "ercot.gis"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeAPI{}
			q := newTestQueue(t, f)
			js := append(jobs(3), tc.job)
			if err := q.Enqueue(context.Background(), js); !errors.Is(err, ErrInvalidJob) {
				t.Fatalf("Enqueue error = %v, want ErrInvalidJob", err)
			}
			if len(f.sendCalls) != 0 {
				t.Fatalf("nothing should have been sent, got %d calls", len(f.sendCalls))
			}
		})
	}
}

func TestEnqueue_derivesTheSameIDAsTheLocalQueue(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{}
	q := newTestQueue(t, f)

	job := core.Job{Source: "puct.filings", Kind: core.KindDiscover, Params: map[string]string{"b": "2", "a": "1"}}
	if err := q.Enqueue(context.Background(), []core.Job{job}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	got := f.sentJobs(t)
	if len(got) != 1 {
		t.Fatalf("sent %d jobs, want 1", len(got))
	}
	if want := queuelocal.DeriveID(job); got[0].ID != want {
		t.Fatalf("derived ID = %q, want %q (must match queue/local)", got[0].ID, want)
	}
}

func TestEnqueue_stampsEnqueuedAtFromTheClockAndPreservesAnExistingOne(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{}
	q := newTestQueue(t, f)

	preset := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	js := []core.Job{
		{Source: "a.b", Kind: core.KindFetch, ID: "zero"},
		{Source: "a.b", Kind: core.KindFetch, ID: "preset", EnqueuedAt: preset},
	}
	if err := q.Enqueue(context.Background(), js); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	got := f.sentJobs(t)
	if !got[0].EnqueuedAt.Equal(testClock.t) {
		t.Fatalf("EnqueuedAt = %v, want the clock's %v", got[0].EnqueuedAt, testClock.t)
	}
	if !got[1].EnqueuedAt.Equal(preset) {
		t.Fatalf("EnqueuedAt = %v, want the preset %v", got[1].EnqueuedAt, preset)
	}
}

// The Job struct must survive an SQS round trip without loss; core.Job's doc
// comment makes that a contract, not an implementation detail.
func TestEnqueue_jobRoundTripsThroughTheMessageBodyWithoutLoss(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{}
	q := newTestQueue(t, f)

	want := core.Job{
		ID:         "fixed-id",
		Source:     "ferc.mbr",
		Kind:       core.KindParse,
		Params:     map[string]string{"key": "raw/ferc/mbr/2026/03/01/abc-file.xlsx", "unicode": "é "},
		Attempt:    3,
		EnqueuedAt: time.Date(2026, 2, 2, 3, 4, 5, 0, time.UTC),
		Priority:   7,
	}
	if err := q.Enqueue(context.Background(), []core.Job{want}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	got := f.sentJobs(t)[0]
	if got.ID != want.ID || got.Source != want.Source || got.Kind != want.Kind ||
		got.Attempt != want.Attempt || got.Priority != want.Priority ||
		!got.EnqueuedAt.Equal(want.EnqueuedAt) || len(got.Params) != len(want.Params) {
		t.Fatalf("round trip lost data:\n got %+v\nwant %+v", got, want)
	}
	for k, v := range want.Params {
		if got.Params[k] != v {
			t.Fatalf("Params[%q] = %q, want %q", k, got.Params[k], v)
		}
	}
}

func TestEnqueue_perEntryFailuresAreReportedWithJobIdentity(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{
		sendFn: func(_ int, in *awssqs.SendMessageBatchInput) (*awssqs.SendMessageBatchOutput, error) {
			return &awssqs.SendMessageBatchOutput{
				Successful: []types.SendMessageBatchResultEntry{{Id: in.Entries[0].Id}},
				Failed: []types.BatchResultErrorEntry{{
					Id:          in.Entries[1].Id,
					Code:        strPtr("InternalError"),
					Message:     strPtr("We encountered an internal error"),
					SenderFault: false,
				}},
			}, nil
		},
	}
	q := newTestQueue(t, f)

	js := []core.Job{
		{Source: "a.b", Kind: core.KindFetch, ID: "ok"},
		{Source: "c.d", Kind: core.KindFetch, ID: "boom"},
	}
	err := q.Enqueue(context.Background(), js)
	if !errors.Is(err, ErrBatchSend) {
		t.Fatalf("Enqueue error = %v, want ErrBatchSend", err)
	}
	var bse *BatchSendError
	if !errors.As(err, &bse) {
		t.Fatalf("error should unwrap to *BatchSendError, got %T", err)
	}
	if len(bse.Failures) != 1 || bse.Failures[0].JobID != "boom" || bse.Failures[0].Source != "c.d" {
		t.Fatalf("failure detail = %+v, want the boom job attributed", bse.Failures)
	}
	if bse.Sent != 1 {
		t.Fatalf("Sent = %d, want 1", bse.Sent)
	}
	if !bse.Retryable() {
		t.Fatalf("a non-sender-fault failure should be retryable")
	}
}

func TestEnqueue_senderFaultIsNotRetryable(t *testing.T) {
	t.Parallel()
	e := &BatchSendError{Failures: []BatchEntryFailure{
		{Code: "InternalError"},
		{Code: "InvalidMessageContents", SenderFault: true},
	}}
	if e.Retryable() {
		t.Fatalf("a sender fault must not be reported as retryable")
	}
	if !strings.Contains(e.Error(), "InvalidMessageContents") {
		t.Fatalf("Error() should name the code, got %q", e.Error())
	}
}

func TestEnqueue_transportErrorIsWrappedWithTheQueueURL(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("connection reset")
	f := &fakeAPI{sendFn: func(int, *awssqs.SendMessageBatchInput) (*awssqs.SendMessageBatchOutput, error) {
		return nil, sentinel
	}}
	q := newTestQueue(t, f)
	err := q.Enqueue(context.Background(), jobs(1))
	if !errors.Is(err, sentinel) {
		t.Fatalf("Enqueue error = %v, want it to wrap %v", err, sentinel)
	}
	if !strings.Contains(err.Error(), testQueueURL) {
		t.Fatalf("error should name the queue, got %q", err)
	}
}

func TestEnqueue_cancelledContextSendsNothing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &fakeAPI{}
	q := newTestQueue(t, f)
	if err := q.Enqueue(ctx, jobs(3)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Enqueue error = %v, want context.Canceled", err)
	}
	if len(f.sendCalls) != 0 {
		t.Fatalf("nothing should have been sent")
	}
}

// The parity-checklist item: SQS supplies the delivery count that queue/local
// tracks itself, and it must land on Job.Attempt.
func TestReceive_mapsApproximateReceiveCountToJobAttempt(t *testing.T) {
	t.Parallel()
	body := func(id string) string {
		b, err := json.Marshal(core.Job{ID: id, Source: "ercot.gis", Kind: core.KindFetch})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return string(b)
	}

	tests := []struct {
		name         string
		msg          types.Message
		wantAttempt  int
		wantHandleIs string
	}{
		{"first delivery", message("m1", "h1", body("a"), 1), 1, "h1"},
		{"first redelivery", message("m2", "h2", body("b"), 2), 2, "h2"},
		{"deep retry", message("m3", "h3", body("c"), 9), 9, "h3"},
		{"attribute absent defaults to first delivery", message("m4", "h4", body("d"), 0), 1, "h4"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeAPI{receiveOut: &awssqs.ReceiveMessageOutput{Messages: []types.Message{tc.msg}}}
			q := newTestQueue(t, f)

			got, err := q.Receive(context.Background(), 10)
			if err != nil {
				t.Fatalf("Receive: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("received %d messages, want 1", len(got))
			}
			if got[0].Job.Attempt != tc.wantAttempt {
				t.Fatalf("Job.Attempt = %d, want %d", got[0].Job.Attempt, tc.wantAttempt)
			}
			if got[0].Handle != tc.wantHandleIs {
				t.Fatalf("Handle = %q, want %q", got[0].Handle, tc.wantHandleIs)
			}
		})
	}
}

func TestAttemptFromAttributes_malformedValuesFallBackToFirstDelivery(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		attrs map[string]string
		want  int
	}{
		{"nil map", nil, 1},
		{"absent", map[string]string{"SentTimestamp": "1"}, 1},
		{"empty", map[string]string{"ApproximateReceiveCount": ""}, 1},
		{"not a number", map[string]string{"ApproximateReceiveCount": "many"}, 1},
		{"zero", map[string]string{"ApproximateReceiveCount": "0"}, 1},
		{"negative", map[string]string{"ApproximateReceiveCount": "-4"}, 1},
		{"padded", map[string]string{"ApproximateReceiveCount": " 5 "}, 5},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := AttemptFromAttributes(tc.attrs); got != tc.want {
				t.Fatalf("AttemptFromAttributes(%v) = %d, want %d", tc.attrs, got, tc.want)
			}
		})
	}
}

func TestReceive_requestsTheReceiveCountAttributeAndClampsTheBatchSize(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{}
	q := newTestQueue(t, f, func(o *Options) {
		o.WaitTime = 30 * time.Second // above the SQS ceiling
		o.VisibilityTimeout = 90 * time.Second
	})
	if _, err := q.Receive(context.Background(), 50); err != nil {
		t.Fatalf("Receive: %v", err)
	}
	in := f.receiveCalls[0]
	if in.MaxNumberOfMessages != MaxReceiveBatch {
		t.Fatalf("MaxNumberOfMessages = %d, want %d", in.MaxNumberOfMessages, MaxReceiveBatch)
	}
	if in.WaitTimeSeconds != 20 {
		t.Fatalf("WaitTimeSeconds = %d, want it clamped to 20", in.WaitTimeSeconds)
	}
	if in.VisibilityTimeout != 90 {
		t.Fatalf("VisibilityTimeout = %d, want 90", in.VisibilityTimeout)
	}
	if len(in.MessageSystemAttributeNames) != 1 ||
		in.MessageSystemAttributeNames[0] != types.MessageSystemAttributeNameApproximateReceiveCount {
		t.Fatalf("MessageSystemAttributeNames = %v, want [ApproximateReceiveCount]", in.MessageSystemAttributeNames)
	}
}

func TestReceive_undecodableMessageIsSkippedNotFatal(t *testing.T) {
	t.Parallel()
	good, err := json.Marshal(core.Job{ID: "g", Source: "a.b", Kind: core.KindFetch})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	f := &fakeAPI{receiveOut: &awssqs.ReceiveMessageOutput{Messages: []types.Message{
		message("bad", "h-bad", "{not json", 1),
		message("nosource", "h-nosource", `{"kind":"fetch"}`, 1),
		message("good", "h-good", string(good), 1),
	}}}
	q := newTestQueue(t, f)

	got, err := q.Receive(context.Background(), 10)
	if err != nil {
		t.Fatalf("Receive: %v", err)
	}
	if len(got) != 1 || got[0].Job.ID != "g" {
		t.Fatalf("received %+v, want only the decodable message", got)
	}
}

func TestReceive_nonPositiveMaxMakesNoCall(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{}
	q := newTestQueue(t, f)
	got, err := q.Receive(context.Background(), 0)
	if err != nil || got != nil {
		t.Fatalf("Receive(0) = %v, %v; want nil, nil", got, err)
	}
	if len(f.receiveCalls) != 0 {
		t.Fatalf("no service call should have been made")
	}
}

func TestDelete_acknowledgesWithTheReceiptHandle(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{}
	q := newTestQueue(t, f)
	if err := q.Delete(context.Background(), core.Message{Handle: "receipt-1"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := derefStr(f.deleteCalls[0].ReceiptHandle); got != "receipt-1" {
		t.Fatalf("ReceiptHandle = %q, want receipt-1", got)
	}
	if got := derefStr(f.deleteCalls[0].QueueUrl); got != testQueueURL {
		t.Fatalf("QueueUrl = %q, want %q", got, testQueueURL)
	}
}

func TestDelete_invalidHandleMapsToErrUnknownHandle(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		handle  string
		apiErr  error
		wantErr error
	}{
		{"empty handle", "", nil, ErrUnknownHandle},
		{"receipt handle is invalid", "h", &types.ReceiptHandleIsInvalid{Message: strPtr("bad handle")}, ErrUnknownHandle},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeAPI{deleteErr: tc.apiErr}
			q := newTestQueue(t, f)
			if err := q.Delete(context.Background(), core.Message{Handle: tc.handle}); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Delete error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestExtend_mapsToChangeMessageVisibility(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		d    time.Duration
		want int32
	}{
		{"zero returns the job immediately", 0, 0},
		{"whole seconds", 45 * time.Second, 45},
		{"sub-second rounds up rather than to zero", 250 * time.Millisecond, 1},
		{"fractional rounds up", 1500 * time.Millisecond, 2},
		{"above the service ceiling is clamped", 24 * time.Hour, int32(MaxVisibilityTimeout / time.Second)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeAPI{}
			q := newTestQueue(t, f)
			if err := q.Extend(context.Background(), core.Message{Handle: "h"}, tc.d); err != nil {
				t.Fatalf("Extend: %v", err)
			}
			if got := f.visCalls[0].VisibilityTimeout; got != tc.want {
				t.Fatalf("VisibilityTimeout = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestExtend_negativeDurationIsRejected(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{}
	q := newTestQueue(t, f)
	if err := q.Extend(context.Background(), core.Message{Handle: "h"}, -time.Second); err == nil {
		t.Fatalf("Extend with a negative duration should fail")
	}
	if len(f.visCalls) != 0 {
		t.Fatalf("no service call should have been made")
	}
}

func TestExtend_messageNotInflightMapsToErrUnknownHandle(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{visErr: &types.MessageNotInflight{Message: strPtr("not in flight")}}
	q := newTestQueue(t, f)
	if err := q.Extend(context.Background(), core.Message{Handle: "h"}, time.Minute); !errors.Is(err, ErrUnknownHandle) {
		t.Fatalf("Extend error = %v, want ErrUnknownHandle", err)
	}
}

func TestExtend_otherServiceErrorsAreNotMisreportedAsUnknownHandle(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("throttled")
	f := &fakeAPI{visErr: sentinel}
	q := newTestQueue(t, f)
	err := q.Extend(context.Background(), core.Message{Handle: "h"}, time.Minute)
	if errors.Is(err, ErrUnknownHandle) {
		t.Fatalf("a throttle must not be reported as an unknown handle: %v", err)
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want it to wrap %v", err, sentinel)
	}
}

func TestDecodeJob(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		body    string
		wantErr bool
		check   func(*testing.T, core.Job)
	}{
		{name: "empty body", body: "", wantErr: true},
		{name: "malformed json", body: "{", wantErr: true},
		{name: "missing source", body: `{"kind":"fetch"}`, wantErr: true},
		{name: "missing kind", body: `{"source":"a.b"}`, wantErr: true},
		{
			name: "unknown fields are tolerated for rolling deploys",
			body: `{"source":"a.b","kind":"fetch","id":"x","future_field":42}`,
			check: func(t *testing.T, j core.Job) {
				if j.ID != "x" {
					t.Fatalf("ID = %q, want x", j.ID)
				}
			},
		},
		{
			name: "missing id is derived deterministically",
			body: `{"source":"a.b","kind":"fetch","params":{"p":"1"}}`,
			check: func(t *testing.T, j core.Job) {
				want := queuelocal.DeriveID(core.Job{Source: "a.b", Kind: core.KindFetch, Params: map[string]string{"p": "1"}})
				if j.ID != want {
					t.Fatalf("ID = %q, want %q", j.ID, want)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := DecodeJob(tc.body)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("DecodeJob(%q) succeeded, want an error", tc.body)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeJob(%q): %v", tc.body, err)
			}
			if tc.check != nil {
				tc.check(t, got)
			}
		})
	}
}

// Priority is a documented divergence: the local queue honours it, SQS cannot.
// The value must still survive the round trip so a job moving back to a local
// runner is unchanged.
func TestEnqueue_priorityIsCarriedButNotActedOn(t *testing.T) {
	t.Parallel()
	f := &fakeAPI{}
	q := newTestQueue(t, f)
	js := []core.Job{
		{Source: "a.b", Kind: core.KindFetch, ID: "low", Priority: 0},
		{Source: "a.b", Kind: core.KindFetch, ID: "high", Priority: 100},
	}
	if err := q.Enqueue(context.Background(), js); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	got := f.sentJobs(t)
	if got[0].ID != "low" || got[1].ID != "high" {
		t.Fatalf("SQS must not reorder by priority; got %q then %q", got[0].ID, got[1].ID)
	}
	if got[1].Priority != 100 {
		t.Fatalf("Priority = %d, want it preserved as 100", got[1].Priority)
	}
}

func TestURL(t *testing.T) {
	t.Parallel()
	q := newTestQueue(t, &fakeAPI{})
	if q.URL() != testQueueURL {
		t.Fatalf("URL() = %q, want %q", q.URL(), testQueueURL)
	}
}
