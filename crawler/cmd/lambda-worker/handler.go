package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
	queuesqs "github.com/matt/energy-crawler/internal/queue/sqs"
	stores3 "github.com/matt/energy-crawler/internal/store/s3"
)

// RequeueParam is the job parameter counting how many times a job has been
// re-enqueued for running out of invocation time.
//
// It is carried in Job.Params rather than in Job.Attempt because a re-enqueue
// creates a brand new SQS message whose ApproximateReceiveCount starts again at
// one. Without a counter that survives the hop, a job that always runs out of
// time would be re-enqueued forever and the redrive policy would never see it.
const RequeueParam = "_requeue"

// ErrPermanent marks an error that retrying cannot fix. A crawler may wrap it
// around a failure it knows is terminal — a malformed parameter, a source that
// has been withdrawn — to have the worker drop the message instead of paying for
// five more deliveries and a dead-letter round trip.
var ErrPermanent = errors.New("permanent failure")

// ErrUnknownSource is returned when Job.Source names no registered crawler.
// It is permanent by construction: the registry is fixed at build time, so the
// same message will fail identically on every redelivery until a deploy changes
// the binary.
var ErrUnknownSource = fmt.Errorf("%w: no crawler registered for this source", ErrPermanent)

// Disposition is what the worker decides to do with one message.
type Disposition int

const (
	// Succeeded means the job completed. The message is acknowledged by omitting
	// it from BatchItemFailures.
	Succeeded Disposition = iota

	// Retry means the failure may clear on its own — a 5xx, a throttle, a
	// transport reset, an exhausted politeness budget, a lapsed deadline. The
	// message is reported in BatchItemFailures so SQS redelivers it, and the
	// redrive policy retires it to the dead-letter queue after maxReceiveCount
	// attempts.
	Retry

	// Dropped means retrying cannot help and the message is acknowledged anyway.
	//
	// This is the poison-message policy, and it is a deliberate trade. Reporting a
	// permanently-broken message as a failure would have SQS redeliver it
	// maxReceiveCount times — every one of them a Lambda invocation that is
	// certain to fail — before the redrive policy retired it. Worse, a batch that
	// contains one poison message and nine good ones would keep re-invoking the
	// worker on the poison one indefinitely if the redrive policy were ever
	// misconfigured.
	//
	// The cost is that a dropped message is gone. It is logged at Error level with
	// the whole job body, so the record survives in CloudWatch Logs and a metric
	// filter on that log line is the alarm to wire up.
	Dropped
)

// String implements fmt.Stringer, for log lines.
func (d Disposition) String() string {
	switch d {
	case Succeeded:
		return "succeeded"
	case Retry:
		return "retry"
	case Dropped:
		return "dropped"
	default:
		return "unknown"
	}
}

// Classify decides what to do about an error returned while handling a job.
//
// The policy is explicit and testable rather than implicit in a chain of if
// statements at the call site, because getting it wrong is expensive in both
// directions: classifying a transient failure as permanent silently loses a
// record, and classifying a permanent failure as transient burns five
// invocations and a dead-letter entry on every occurrence.
//
// Permanent, in order of specificity:
//
//   - anything wrapping ErrPermanent, including ErrUnknownSource;
//   - a message body that is not a valid Job (queuesqs.ErrInvalidJob) — the
//     bytes will not become valid on redelivery;
//   - a job too large for SQS (queuesqs.ErrMessageTooLarge) — the same job will
//     be the same size next time;
//   - an invalid object key (stores3.ErrInvalidKey) — a crawler bug, not a
//     transient condition;
//   - a request the fetch client refuses outright (fetch.ErrInvalidRequest), or
//     a path robots.txt disallows (fetch.ErrRobotsDisallowed). The second is the
//     interesting one: a disallowed path is a decision by the site operator, and
//     retrying it four more times is precisely the behaviour that gets a crawler
//     blocked.
//
// Everything else retries, including context.DeadlineExceeded: running out of
// invocation time says nothing about whether the work can succeed.
func Classify(err error) Disposition {
	if err == nil {
		return Succeeded
	}
	switch {
	case errors.Is(err, ErrPermanent),
		errors.Is(err, queuesqs.ErrInvalidJob),
		errors.Is(err, queuesqs.ErrMessageTooLarge),
		errors.Is(err, stores3.ErrInvalidKey),
		errors.Is(err, fetch.ErrInvalidRequest),
		errors.Is(err, fetch.ErrRobotsDisallowed):
		return Dropped
	}
	// A missing object (fs.ErrNotExist) is deliberately NOT in the list above.
	// A parse job whose artifact is absent usually means the fetch that should
	// have written it has not landed yet, and that does clear on redelivery.
	// Retry is the safer default for anything less specific than the cases named
	// above.
	return Retry
}

// Deps is everything the handler needs, injected so the whole thing is testable
// without AWS.
type Deps struct {
	// Registry resolves Job.Source to a crawler.
	Registry core.Registry
	// Crawler dependencies handed to each Crawler.Handle call.
	Crawler core.Deps
	// Queue is where follow-on and re-enqueued jobs go. Usually a *Router.
	Queue core.Queue
	// Clock supplies "now" for deadline arithmetic.
	Clock core.Clock
	// Log is the worker's own logger.
	Log core.Logger
	// DeadlineMargin is how much of the invocation's remaining time is held back
	// for finishing cleanly.
	DeadlineMargin time.Duration
	// MaxRequeues caps deadline-driven re-enqueues of one job.
	MaxRequeues int
}

// Handler processes SQS batches. One instance is built at cold start and reused
// across every warm invocation.
type Handler struct {
	deps Deps
}

// NewHandler validates deps and returns a Handler.
func NewHandler(deps Deps) (*Handler, error) {
	switch {
	case deps.Registry == nil:
		return nil, errors.New("lambda-worker: Registry is required")
	case deps.Queue == nil:
		return nil, errors.New("lambda-worker: Queue is required")
	case deps.Clock == nil:
		return nil, errors.New("lambda-worker: Clock is required")
	case deps.Log == nil:
		return nil, errors.New("lambda-worker: Log is required")
	}
	if deps.DeadlineMargin <= 0 {
		deps.DeadlineMargin = DefaultDeadlineMargin
	}
	if deps.MaxRequeues < 0 {
		deps.MaxRequeues = 0
	}
	return &Handler{deps: deps}, nil
}

// Handle processes one SQS batch and reports which messages failed.
//
// # Partial batch failure
//
// The response names only the messages that must be redelivered. Without it, one
// poison message in a batch of ten fails the whole invocation and SQS redelivers
// all ten — re-running nine jobs that already succeeded, every time, forever.
// This requires ReportBatchItemFailures on the event-source mapping; it is set
// in deploy/ and the two must stay together, because the handler returning
// itemIdentifiers that Lambda has not been told to read is silently ignored.
//
// # Deadline awareness
//
// Before starting each message the handler checks how much invocation time
// remains. Once that drops below DeadlineMargin it stops, re-enqueues every
// message it has not started, acknowledges them, and returns normally. Being
// killed at the timeout instead would discard the batch response altogether, so
// even the messages that had already succeeded would be redelivered.
//
// Each job also runs under a context whose deadline is the invocation deadline
// minus the margin, so a crawler blocked on a slow origin is cancelled in time
// to be reported rather than being terminated mid-write.
//
// Handle never returns a non-nil error. Returning one would mark the entire
// batch as failed and discard the per-message result that was just computed.
func (h *Handler) Handle(ctx context.Context, event events.SQSEvent) (events.SQSEventResponse, error) {
	var resp events.SQSEventResponse
	if len(event.Records) == 0 {
		return resp, nil
	}

	deadline, hasDeadline := ctx.Deadline()
	log := h.deps.Log.With("records", len(event.Records))

	for i, rec := range event.Records {
		if hasDeadline {
			remaining := deadline.Sub(h.deps.Clock.Now())
			if remaining <= h.deps.DeadlineMargin {
				log.Warn("lambda-worker: out of invocation time, deferring the rest of the batch",
					"remaining", remaining.String(),
					"margin", h.deps.DeadlineMargin.String(),
					"deferred", len(event.Records)-i)
				h.deferRemaining(ctx, event.Records[i:], &resp)
				return resp, nil
			}
		}

		jobCtx, cancel := ctx, context.CancelFunc(func() {})
		if hasDeadline {
			jobCtx, cancel = context.WithDeadline(ctx, deadline.Add(-h.deps.DeadlineMargin))
		}
		disposition := h.handleRecord(jobCtx, rec)
		cancel()

		if disposition == Retry {
			resp.BatchItemFailures = append(resp.BatchItemFailures,
				events.SQSBatchItemFailure{ItemIdentifier: rec.MessageId})
		}
	}
	return resp, nil
}

// handleRecord processes one message and returns what should happen to it.
func (h *Handler) handleRecord(ctx context.Context, rec events.SQSMessage) Disposition {
	job, err := queuesqs.DecodeJob(rec.Body)
	if err != nil {
		// The body is not a job and never will be. Log the raw body: it is the
		// only copy that will exist after this message is acknowledged.
		h.deps.Log.Error("lambda-worker: dropping an undecodable message",
			"message_id", rec.MessageId, "error", err, "body", rec.Body)
		return Dropped
	}

	// The parity requirement: SQS supplies the delivery count that the local
	// queue tracks itself. A crawler that widens its backoff on retry sees
	// nothing without this.
	job.Attempt = queuesqs.AttemptFromAttributes(rec.Attributes)

	log := h.deps.Log.With(
		"message_id", rec.MessageId,
		"job_id", job.ID,
		"source", job.Source,
		"kind", string(job.Kind),
		"attempt", job.Attempt,
	)

	crawler, ok := h.deps.Registry.Get(job.Source)
	if !ok {
		log.Error("lambda-worker: dropping a job for an unregistered source; retrying cannot help until a deploy changes the binary",
			"registered", h.deps.Registry.Names(), "error", ErrUnknownSource)
		return Dropped
	}

	start := h.deps.Clock.Now()
	result, err := crawler.Handle(ctx, job, h.deps.Crawler)
	elapsed := h.deps.Clock.Since(start)

	if err != nil {
		disposition := Classify(err)
		log.Error("lambda-worker: job failed",
			"error", err, "disposition", disposition.String(), "elapsed", elapsed.String())
		return disposition
	}

	// Follow-on work is enqueued before acknowledging. If this fails the job is
	// retried: re-running Handle is required to be idempotent, and losing a
	// discovery fan-out silently would lose a whole crawl.
	if len(result.NextJobs) > 0 {
		if enqErr := h.deps.Queue.Enqueue(ctx, result.NextJobs); enqErr != nil {
			disposition := Classify(enqErr)
			log.Error("lambda-worker: job succeeded but its follow-on jobs could not be enqueued",
				"error", enqErr, "next_jobs", len(result.NextJobs), "disposition", disposition.String())
			return disposition
		}
	}

	log.Info("lambda-worker: job complete",
		"artifacts", len(result.ArtifactKeys),
		"records", result.RecordCount,
		"next_jobs", len(result.NextJobs),
		"not_modified", result.NotModified,
		"elapsed", elapsed.String(),
		"notes", result.Notes)
	return Succeeded
}

// deferRemaining re-enqueues messages the invocation has no time to start.
//
// Each job's requeue counter is incremented. Past MaxRequeues a job is reported
// as a batch item failure instead, so that SQS's own delivery count — and
// therefore the redrive policy — takes over: a job that runs out of time on
// every invocation must eventually reach the dead-letter queue rather than
// circulating indefinitely under a fresh message ID each time.
//
// If the re-enqueue itself fails, every remaining message is reported as a batch
// item failure. That is the safe fallback: SQS redelivers them, which is exactly
// what the re-enqueue was trying to arrange.
func (h *Handler) deferRemaining(ctx context.Context, recs []events.SQSMessage, resp *events.SQSEventResponse) {
	var (
		toEnqueue []core.Job
		enqueued  []string // message IDs acknowledged once the enqueue succeeds
	)

	for _, rec := range recs {
		job, err := queuesqs.DecodeJob(rec.Body)
		if err != nil {
			h.deps.Log.Error("lambda-worker: dropping an undecodable deferred message",
				"message_id", rec.MessageId, "error", err, "body", rec.Body)
			continue // Dropped: acknowledged by omission
		}
		job.Attempt = queuesqs.AttemptFromAttributes(rec.Attributes)

		requeues := requeueCount(job) + 1
		if requeues > h.deps.MaxRequeues {
			h.deps.Log.Warn("lambda-worker: job has exhausted its requeue budget; letting SQS redeliver so the redrive policy can retire it",
				"message_id", rec.MessageId, "job_id", job.ID, "source", job.Source,
				"requeues", requeues-1, "max_requeues", h.deps.MaxRequeues)
			resp.BatchItemFailures = append(resp.BatchItemFailures,
				events.SQSBatchItemFailure{ItemIdentifier: rec.MessageId})
			continue
		}
		toEnqueue = append(toEnqueue, withRequeueCount(job, requeues))
		enqueued = append(enqueued, rec.MessageId)
	}

	if len(toEnqueue) == 0 {
		return
	}
	// Use the parent context, not a per-job one: this runs after the handler has
	// decided it is out of time, and the margin exists precisely so this call has
	// room to complete.
	if err := h.deps.Queue.Enqueue(ctx, toEnqueue); err != nil {
		h.deps.Log.Error("lambda-worker: could not re-enqueue deferred jobs; falling back to SQS redelivery",
			"error", err, "deferred", len(toEnqueue))
		for _, id := range enqueued {
			resp.BatchItemFailures = append(resp.BatchItemFailures,
				events.SQSBatchItemFailure{ItemIdentifier: id})
		}
		return
	}
	h.deps.Log.Info("lambda-worker: deferred jobs re-enqueued", "count", len(toEnqueue))
}

// requeueCount reads the requeue counter from a job's params. An absent or
// unparseable value is zero: a corrupt counter must not make a job immortal.
func requeueCount(job core.Job) int {
	raw, ok := job.Params[RequeueParam]
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// withRequeueCount returns a copy of job carrying the given requeue counter.
//
// The params map is copied rather than mutated: Job values are passed by value
// but their maps are shared, and mutating one would change the caller's job too.
// The job ID is cleared so the queue re-derives it — a job whose params changed
// is, by the deterministic-ID rule, a different job.
func withRequeueCount(job core.Job, n int) core.Job {
	params := make(map[string]string, len(job.Params)+1)
	for k, v := range job.Params {
		params[k] = v
	}
	params[RequeueParam] = strconv.Itoa(n)
	job.Params = params
	job.ID = ""
	return job
}
