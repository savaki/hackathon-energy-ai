// Package sqs implements core.Queue on Amazon SQS: the AWS counterpart of
// internal/queue/local.
//
// # What this adapter is for
//
// In production the queue is push-driven — an SQS event-source mapping invokes
// cmd/lambda-worker with a batch of messages — so Receive and Delete are never
// called by the Lambda path. They exist so a local runner can be pointed at a
// real SQS queue for an end-to-end rehearsal, and because core.Queue requires
// them. Enqueue and Extend are the two methods the deployed system depends on:
// Enqueue is how discovery fans out, and Extend backs deadline-aware workers.
//
// # Deliberate divergences from internal/queue/local
//
// Recorded here and in NOTES-aws.md so they are decisions rather than
// surprises.
//
//   - Job.Priority is ignored. SQS has no priority. The AWS equivalent is one
//     queue per priority class or rate-limit domain, each with its own reserved
//     concurrency, which is how docs/ARCHITECTURE.md separates slow hosts from
//     fast ones anyway. Nothing may depend on ordering for correctness.
//   - There is no enqueue-time deduplication and none is emulated. The local
//     queue's Options.DedupeOnEnqueue is a development convenience with no
//     standard-SQS equivalent; the nearest analogue is a FIFO queue with
//     content-based deduplication, which brings ordering and throughput
//     constraints this system does not want. Standard SQS is the reference
//     behaviour: at-least-once, duplicates admitted.
//   - Dead-lettering is configured on the queue (a redrive policy with
//     maxReceiveCount), not implemented here. See deploy/.
//   - Job.Attempt comes from SQS's ApproximateReceiveCount system attribute
//     rather than from a counter this package keeps.
//
// # Concurrency
//
// A Queue is stateless apart from its configuration and is safe for concurrent
// use by many goroutines. The underlying SQS client is safe for concurrent use
// by design.
package sqs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/logging"
	queuelocal "github.com/matt/energy-crawler/internal/queue/local"
)

const (
	// MaxBatchEntries is the number of messages SendMessageBatch accepts in one
	// call. Enqueue splits on it.
	MaxBatchEntries = 10

	// MaxMessageBytes is the SQS payload limit: 256 KiB. It applies twice — to
	// one message, and to the sum of all message bodies in a batch. Both are
	// enforced here, because exceeding either turns into an opaque
	// BatchRequestTooLong from the service rather than a message naming the job
	// that caused it.
	MaxMessageBytes = 256 * 1024

	// MaxReceiveBatch is the largest number of messages ReceiveMessage returns.
	MaxReceiveBatch = 10

	// MaxVisibilityTimeout is the SQS ceiling for ChangeMessageVisibility: 12
	// hours from the moment the message was received.
	MaxVisibilityTimeout = 12 * time.Hour

	// MaxLongPoll is the SQS ceiling for ReceiveMessage's WaitTimeSeconds.
	MaxLongPoll = 20 * time.Second
)

var (
	// ErrInvalidJob is returned by Enqueue for a job that cannot be dispatched —
	// one with no Source or no Kind. Matches queue/local.ErrInvalidJob in intent;
	// the two are separate sentinels because they name different packages in
	// their messages.
	ErrInvalidJob = errors.New("queue/sqs: invalid job")

	// ErrMessageTooLarge is returned when a single job serialises to more than
	// MaxMessageBytes. It is reported explicitly, before anything is sent, rather
	// than being allowed to fail as a service-side BatchRequestTooLong: an
	// oversized job means a crawler is putting a payload in Params that belongs
	// in the object store, and the error has to say which job.
	ErrMessageTooLarge = errors.New("queue/sqs: job exceeds the SQS message size limit")

	// ErrBatchSend is returned when SendMessageBatch reports per-entry failures.
	// Use errors.As with *BatchSendError for the per-entry detail.
	ErrBatchSend = errors.New("queue/sqs: SendMessageBatch reported failed entries")

	// ErrUnknownHandle is returned by Delete and Extend when SQS rejects the
	// receipt handle: it was never valid, it belongs to a previous receive of a
	// message that has since been redelivered, or (for Extend) the message is no
	// longer in flight. It mirrors queue/local.ErrUnknownHandle, and means the
	// same thing — the caller no longer owns the job.
	ErrUnknownHandle = errors.New("queue/sqs: unknown or expired receipt handle")

	// ErrNoQueueURL is returned by New when Options.QueueURL is empty.
	ErrNoQueueURL = errors.New("queue/sqs: QueueURL is required")

	// ErrNoClient is returned by New when Options.Client is nil.
	ErrNoClient = errors.New("queue/sqs: Client is required")
)

// API is the subset of *sqs.Client this package uses.
//
// Depending on an interface rather than the concrete client is what lets the
// tests run with a fake: nothing in this repository's test suite makes a real
// AWS call, needs credentials, or opens a socket.
type API interface {
	SendMessageBatch(ctx context.Context, in *sqs.SendMessageBatchInput, optFns ...func(*sqs.Options)) (*sqs.SendMessageBatchOutput, error)
	ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, optFns ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error)
	DeleteMessage(ctx context.Context, in *sqs.DeleteMessageInput, optFns ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error)
	ChangeMessageVisibility(ctx context.Context, in *sqs.ChangeMessageVisibilityInput, optFns ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityOutput, error)
}

// Compile-time proof that the real client satisfies API. If the SDK changes a
// signature, this fails at build time rather than at the first deploy.
var _ API = (*sqs.Client)(nil)

// Options configures New. Client and QueueURL are required; everything else has
// a documented default.
type Options struct {
	// Client is the SQS client. Required.
	Client API
	// QueueURL is the fully-qualified queue URL. Required. One Queue instance
	// addresses one queue, because one queue is one rate-limit domain.
	QueueURL string

	// Clock supplies "now" for EnqueuedAt stamping. Nil means the real clock.
	Clock core.Clock
	// Log receives warnings about messages that could not be decoded. Nil means
	// discard.
	Log core.Logger

	// WaitTime enables SQS long polling on Receive. Zero (the default) means
	// short polling, which matches queue/local.Receive's non-blocking contract.
	// Values above MaxLongPoll are clamped. Only the local runner calls Receive,
	// so this knob does not affect the deployed system.
	WaitTime time.Duration

	// VisibilityTimeout overrides the queue's default visibility timeout for
	// messages returned by Receive. Zero means "use the queue's setting", which
	// is the right default: the timeout belongs with the queue's redrive policy
	// in Terraform, not scattered across callers.
	VisibilityTimeout time.Duration

	// MaxPayloadBytes lowers the payload cap used for batch splitting. Values
	// that are non-positive or above MaxMessageBytes mean MaxMessageBytes — the
	// service limit can be lowered but never raised. It exists so tests can
	// exercise the splitting logic without allocating a quarter of a megabyte
	// per case; production has no reason to set it.
	MaxPayloadBytes int
}

// Queue is a core.Queue backed by one SQS queue.
type Queue struct {
	client     API
	url        string
	clk        core.Clock
	log        core.Logger
	waitTime   int32
	visibility int32
	maxPayload int
}

// New returns a Queue addressing opts.QueueURL.
//
//	q, err := sqs.New(sqs.Options{
//	        Client:   sqs.NewFromConfig(awsCfg),
//	        QueueURL: os.Getenv("QUEUE_URL"),
//	})
//
// It validates configuration eagerly so a misconfigured worker fails at cold
// start with a legible message instead of on its first message.
func New(opts Options) (*Queue, error) {
	if opts.Client == nil {
		return nil, ErrNoClient
	}
	if strings.TrimSpace(opts.QueueURL) == "" {
		return nil, ErrNoQueueURL
	}

	clk := opts.Clock
	if clk == nil {
		clk = clock.Real()
	}
	log := opts.Log
	if log == nil {
		log = logging.Discard()
	}

	maxPayload := opts.MaxPayloadBytes
	if maxPayload <= 0 || maxPayload > MaxMessageBytes {
		maxPayload = MaxMessageBytes
	}

	q := &Queue{
		client:     opts.Client,
		url:        opts.QueueURL,
		clk:        clk,
		log:        log,
		maxPayload: maxPayload,
	}
	if opts.WaitTime > 0 {
		q.waitTime = int32(min(opts.WaitTime, MaxLongPoll) / time.Second)
	}
	if opts.VisibilityTimeout > 0 {
		q.visibility = clampSeconds(opts.VisibilityTimeout)
	}
	return q, nil
}

// URL returns the queue URL this Queue addresses, for logging and for
// `crawlctl inspect`.
func (q *Queue) URL() string { return q.url }

// Enqueue sends jobs to SQS using SendMessageBatch.
//
// Batching is bounded by two limits, both of which are enforced here:
// MaxBatchEntries messages per call, and MaxMessageBytes for the sum of the
// bodies in one call. A job whose own body exceeds MaxMessageBytes is rejected
// with ErrMessageTooLarge before any request is made, so an oversized job never
// half-sends a batch.
//
// A job with an empty ID is given the same deterministic ID the local queue
// derives (queue/local.DeriveID: sha256 over source, kind and sorted params),
// so the same job carries the same ID on both sides of the seam. A zero
// EnqueuedAt is stamped from the clock.
//
// Enqueue is not atomic across batches: sending 25 jobs is three service calls,
// and a failure on the third leaves the first twenty in the queue. That is
// inherent to SQS and is safe because every Job.ID is deterministic and every
// Crawler.Handle is required to be idempotent — a retry re-sends duplicates that
// the system is already built to tolerate.
func (q *Queue) Enqueue(ctx context.Context, jobs []core.Job) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(jobs) == 0 {
		return nil
	}

	// Serialise and validate everything before sending anything, so a bad job at
	// index 20 is reported without having already enqueued the first 19.
	bodies := make([]string, len(jobs))
	now := q.clk.Now()
	for i, job := range jobs {
		if job.Source == "" || job.Kind == "" {
			return fmt.Errorf("%w: jobs[%d] has empty Source or Kind", ErrInvalidJob, i)
		}
		if job.ID == "" {
			job.ID = queuelocal.DeriveID(job)
		}
		if job.EnqueuedAt.IsZero() {
			job.EnqueuedAt = now
		}
		b, err := json.Marshal(job)
		if err != nil {
			return fmt.Errorf("queue/sqs: encode job %q: %w", job.ID, err)
		}
		if len(b) > q.maxPayload {
			return fmt.Errorf("%w: job %q (%s, %s) is %d bytes, limit is %d — move bulk data to the object store and pass a key",
				ErrMessageTooLarge, job.ID, job.Source, job.Kind, len(b), q.maxPayload)
		}
		bodies[i] = string(b)
	}

	for start := 0; start < len(bodies); {
		end, size := start, 0
		for end < len(bodies) && end-start < MaxBatchEntries && size+len(bodies[end]) <= q.maxPayload {
			size += len(bodies[end])
			end++
		}
		// Each body is individually within the cap, so end always advances and
		// this loop always terminates.
		if err := q.sendBatch(ctx, jobs[start:end], bodies[start:end]); err != nil {
			return err
		}
		start = end
	}
	return nil
}

// sendBatch issues one SendMessageBatch for an already-validated, already-split
// slice of jobs.
func (q *Queue) sendBatch(ctx context.Context, jobs []core.Job, bodies []string) error {
	entries := make([]types.SendMessageBatchRequestEntry, len(bodies))
	for i := range bodies {
		// Entry IDs need only be unique within the request; the positional index
		// is the simplest thing that satisfies the character restrictions
		// (alphanumeric, hyphen, underscore) whatever a Job.ID contains.
		entries[i] = types.SendMessageBatchRequestEntry{
			Id:          strPtr(strconv.Itoa(i)),
			MessageBody: strPtr(bodies[i]),
		}
	}

	out, err := q.client.SendMessageBatch(ctx, &sqs.SendMessageBatchInput{
		QueueUrl: strPtr(q.url),
		Entries:  entries,
	})
	if err != nil {
		return fmt.Errorf("queue/sqs: send %d jobs to %s: %w", len(entries), q.url, err)
	}
	if out == nil || len(out.Failed) == 0 {
		return nil
	}

	bse := &BatchSendError{QueueURL: q.url, Sent: len(entries) - len(out.Failed)}
	for _, f := range out.Failed {
		fail := BatchEntryFailure{
			Code:        derefStr(f.Code),
			Message:     derefStr(f.Message),
			SenderFault: f.SenderFault,
		}
		// Map the positional entry ID back to the job it came from. A malformed
		// or absent ID must not panic — report it as unattributed rather than
		// indexing blind.
		if idx, convErr := strconv.Atoi(derefStr(f.Id)); convErr == nil && idx >= 0 && idx < len(jobs) {
			fail.JobID = jobs[idx].ID
			fail.Source = jobs[idx].Source
		}
		bse.Failures = append(bse.Failures, fail)
	}
	return bse
}

// BatchEntryFailure is one entry SQS refused within an otherwise accepted
// SendMessageBatch call.
type BatchEntryFailure struct {
	// JobID is the Job.ID of the refused entry, empty if SQS returned an entry
	// ID that could not be attributed.
	JobID string
	// Source is the refused job's registry name, for the same reason.
	Source string
	// Code is the SQS error code, e.g. "InternalError".
	Code string
	// Message is the SQS explanation.
	Message string
	// SenderFault distinguishes a request the caller must fix (true) from a
	// service-side condition a retry may clear (false).
	SenderFault bool
}

// BatchSendError reports the per-entry failures of a SendMessageBatch call that
// itself succeeded. SQS returns HTTP 200 with a Failed list, so without this the
// failure would be invisible.
type BatchSendError struct {
	// QueueURL is the queue the batch was sent to.
	QueueURL string
	// Sent is how many entries in the same call were accepted. They are in the
	// queue and will be delivered; a retry of the whole slice therefore
	// duplicates them, which is safe because Handle is required to be idempotent.
	Sent int
	// Failures lists every refused entry.
	Failures []BatchEntryFailure
}

// Error implements error.
func (e *BatchSendError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "queue/sqs: %d of %d entries failed to send to %s",
		len(e.Failures), len(e.Failures)+e.Sent, e.QueueURL)
	for _, f := range e.Failures {
		fmt.Fprintf(&b, "; job %q: %s: %s (sender_fault=%t)", f.JobID, f.Code, f.Message, f.SenderFault)
	}
	return b.String()
}

// Is lets errors.Is(err, ErrBatchSend) classify this error.
func (e *BatchSendError) Is(target error) bool { return target == ErrBatchSend }

// Retryable reports whether every failure was service-side, meaning the caller
// may re-send the failed jobs. A sender fault will fail identically on retry and
// needs a human.
func (e *BatchSendError) Retryable() bool {
	for _, f := range e.Failures {
		if f.SenderFault {
			return false
		}
	}
	return len(e.Failures) > 0
}

// Receive returns up to max jobs from the queue.
//
// It is used only by a local runner pointed at a real queue: in AWS the
// event-source mapping delivers messages to the Lambda handler and nothing
// calls this. max is clamped to MaxReceiveBatch, the service limit.
//
// Job.Attempt is set from the ApproximateReceiveCount system attribute — 1 on
// first delivery, 2 on the first redelivery — which is the SQS equivalent of the
// counter queue/local keeps itself. A crawler that widens its backoff on retry
// sees the same values on both sides.
//
// A message whose body is not a decodable Job is logged and skipped rather than
// failing the whole call. It stays in flight, becomes visible again, and is
// retired by the queue's redrive policy after maxReceiveCount deliveries — which
// is exactly where an undecodable message belongs, and is why the redrive policy
// in deploy/ is not optional.
func (q *Queue) Receive(ctx context.Context, max int) ([]core.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if max <= 0 {
		return nil, nil
	}

	in := &sqs.ReceiveMessageInput{
		QueueUrl:                    strPtr(q.url),
		MaxNumberOfMessages:         int32(min(max, MaxReceiveBatch)),
		WaitTimeSeconds:             q.waitTime,
		MessageSystemAttributeNames: []types.MessageSystemAttributeName{types.MessageSystemAttributeNameApproximateReceiveCount},
	}
	if q.visibility > 0 {
		in.VisibilityTimeout = q.visibility
	}

	out, err := q.client.ReceiveMessage(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("queue/sqs: receive from %s: %w", q.url, err)
	}
	if out == nil {
		return nil, nil
	}

	msgs := make([]core.Message, 0, len(out.Messages))
	for _, m := range out.Messages {
		job, decodeErr := DecodeJob(derefStr(m.Body))
		if decodeErr != nil {
			q.log.Warn("queue/sqs: skipping undecodable message; the redrive policy will retire it",
				"queue_url", q.url, "message_id", derefStr(m.MessageId), "error", decodeErr)
			continue
		}
		job.Attempt = AttemptFromAttributes(m.Attributes)
		msgs = append(msgs, core.Message{Job: job, Handle: derefStr(m.ReceiptHandle)})
	}
	return msgs, nil
}

// Delete acknowledges a message so SQS stops redelivering it.
//
// An invalid or expired receipt handle is reported as ErrUnknownHandle, the same
// sentinel and the same meaning as in queue/local: the caller no longer owns the
// job, another worker may already have done the same work, and the caller's
// result may be a duplicate.
func (q *Queue) Delete(ctx context.Context, m core.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.Handle == "" {
		return fmt.Errorf("%w: empty handle", ErrUnknownHandle)
	}
	_, err := q.client.DeleteMessage(ctx, &sqs.DeleteMessageInput{
		QueueUrl:      strPtr(q.url),
		ReceiptHandle: strPtr(m.Handle),
	})
	if err != nil {
		return q.wrapHandleError("delete", m.Handle, err)
	}
	return nil
}

// Extend renews the visibility timeout of a message to d from now, via
// ChangeMessageVisibility.
//
// d of zero returns the message to the queue immediately, matching
// queue/local.Extend(m, 0). Negative durations are rejected, also matching
// local. Values above MaxVisibilityTimeout are clamped to the service limit
// rather than being sent and refused. Sub-second values round up, so an
// extension is never silently shortened to nothing.
//
// This is the method deadline-aware workers depend on: a job that will outlive
// its visibility timeout extends rather than being redelivered while it is still
// running.
func (q *Queue) Extend(ctx context.Context, m core.Message, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d < 0 {
		return fmt.Errorf("queue/sqs: extend %q: negative duration %v", m.Handle, d)
	}
	if m.Handle == "" {
		return fmt.Errorf("%w: empty handle", ErrUnknownHandle)
	}
	_, err := q.client.ChangeMessageVisibility(ctx, &sqs.ChangeMessageVisibilityInput{
		QueueUrl:          strPtr(q.url),
		ReceiptHandle:     strPtr(m.Handle),
		VisibilityTimeout: clampSeconds(d),
	})
	if err != nil {
		return q.wrapHandleError("extend", m.Handle, err)
	}
	return nil
}

// wrapHandleError maps the SQS errors that mean "this handle is no good" onto
// ErrUnknownHandle, so callers can classify with one errors.Is regardless of
// which adapter they are running against.
func (q *Queue) wrapHandleError(op, handle string, err error) error {
	var invalid *types.ReceiptHandleIsInvalid
	var notInflight *types.MessageNotInflight
	if errors.As(err, &invalid) || errors.As(err, &notInflight) {
		return fmt.Errorf("queue/sqs: %s %q: %w: %v", op, truncate(handle, 24), ErrUnknownHandle, err)
	}
	return fmt.Errorf("queue/sqs: %s message on %s: %w", op, q.url, err)
}

// DecodeJob parses an SQS message body into a core.Job, rejecting bodies that
// decode but could never be dispatched.
//
// It is exported because the Lambda handler decodes message bodies from an
// events.SQSEvent without going through Receive, and the two paths must agree on
// what counts as a valid message.
func DecodeJob(body string) (core.Job, error) {
	if body == "" {
		return core.Job{}, errors.New("queue/sqs: empty message body")
	}
	// Unknown fields are ignored rather than rejected: a producer deployed ahead
	// of its consumers may have added a field, and refusing the whole message
	// would turn a rolling deploy into an outage. Genuinely malformed JSON still
	// fails here.
	var job core.Job
	if err := json.Unmarshal([]byte(body), &job); err != nil {
		return core.Job{}, fmt.Errorf("queue/sqs: decode message body: %w", err)
	}
	if job.Source == "" || job.Kind == "" {
		return core.Job{}, fmt.Errorf("%w: decoded message has empty Source or Kind", ErrInvalidJob)
	}
	if job.ID == "" {
		job.ID = queuelocal.DeriveID(job)
	}
	return job, nil
}

// AttemptFromAttributes returns the delivery count for a message from its SQS
// system attributes, which is what core.Job.Attempt means.
//
// It returns 1 — first delivery — when the attribute is absent or unparseable.
// Guessing low is the safe direction: a crawler that widens its backoff by
// attempt then behaves as if it were the first try, which is merely impolite,
// whereas guessing high would make a first delivery look like an exhausted retry
// and could skip work.
func AttemptFromAttributes(attrs map[string]string) int {
	raw, ok := attrs[string(types.MessageSystemAttributeNameApproximateReceiveCount)]
	if !ok {
		return 1
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// clampSeconds converts d to whole seconds within the SQS visibility range,
// rounding up so a sub-second extension is never truncated to zero (which would
// mean "make it visible now" — the opposite of what the caller asked for).
func clampSeconds(d time.Duration) int32 {
	if d <= 0 {
		return 0
	}
	if d > MaxVisibilityTimeout {
		d = MaxVisibilityTimeout
	}
	secs := int64(math.Ceil(d.Seconds()))
	return int32(secs)
}

func strPtr(s string) *string { return &s }

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// truncate shortens a receipt handle for an error message. Handles are long,
// opaque and occasionally hundreds of bytes; the prefix is enough to correlate
// with a log line. It cuts on a rune boundary so a malformed handle cannot put
// half a code point in an error message.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// Compile-time proof that the implementation satisfies the contract.
var _ core.Queue = (*Queue)(nil)
