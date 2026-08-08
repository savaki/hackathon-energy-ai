// Package core defines the contract every crawler, adapter and worker builds
// against. Nothing in this package may import an AWS SDK, a concrete storage
// engine, or a specific HTTP client — it is the seam that lets the same crawler
// code run from a laptop against the filesystem and in AWS Lambda against
// SQS/S3/DynamoDB.
package core

import (
	"context"
	"io"
	"time"
)

// JobKind identifies what a worker should do with a Job. Splitting discovery
// from fetching is what makes the system queue-native: a single Discover job
// fans out into hundreds of independent Fetch jobs that Lambda workers consume
// in parallel, rather than one long-running process walking a site serially.
type JobKind string

const (
	// KindDiscover enumerates available work for a source and enqueues
	// KindFetch jobs. Cheap, runs on a schedule.
	KindDiscover JobKind = "discover"
	// KindFetch retrieves exactly one artifact (a file, an API page) and
	// persists it verbatim to the object store.
	KindFetch JobKind = "fetch"
	// KindParse turns a stored raw artifact into typed records. Separated from
	// fetch so a parser bug is replayable against already-captured bytes
	// without re-hitting a government website.
	KindParse JobKind = "parse"
)

// Job is one unit of work. It must be JSON-round-trippable without loss: the
// same struct travels through an in-process channel locally and through an SQS
// message body in AWS.
type Job struct {
	// ID is deterministic — derived from Source+Kind+Params — so that
	// re-enqueueing identical work is detectable and idempotent.
	ID     string            `json:"id"`
	Source string            `json:"source"` // registry name, e.g. "ercot.gis"
	Kind   JobKind           `json:"kind"`
	Params map[string]string `json:"params,omitempty"`

	// Attempt is incremented by the runtime on redelivery. Crawlers may use it
	// to widen backoff or degrade gracefully.
	Attempt    int       `json:"attempt"`
	EnqueuedAt time.Time `json:"enqueued_at"`

	// Priority lets discovery of a fast-changing source (PUCT daily filings)
	// jump ahead of a monthly bulk download. Higher runs first where the queue
	// implementation supports it; SQS ignores it (use separate queues instead).
	Priority int `json:"priority,omitempty"`
}

// Result reports what a Job produced. Workers return it for metrics and so the
// runtime can decide whether to enqueue follow-on work.
type Result struct {
	// ArtifactKeys are object-store keys written verbatim from the source.
	ArtifactKeys []string `json:"artifact_keys,omitempty"`
	// RecordKeys are object-store keys of emitted record batches.
	RecordKeys []string `json:"record_keys,omitempty"`
	// RecordCount is the number of Envelopes emitted.
	RecordCount int `json:"record_count"`
	// NextJobs are follow-on jobs to enqueue (discovery fan-out, pagination).
	NextJobs []Job `json:"next_jobs,omitempty"`
	// NotModified is true when the source returned 304 or the content hash was
	// unchanged. A no-op is a success, not a failure — but it must be visible
	// so "liveness" claims can be audited.
	NotModified bool `json:"not_modified"`
	// Notes carries human-readable detail for the run manifest.
	Notes string `json:"notes,omitempty"`
}

// Envelope wraps every emitted record. The envelope is uniform across sources
// so that downstream storage (JSONL on disk, S3 + Athena/Glue in AWS) has one
// schema, while Payload stays source-specific and strongly typed at the edges.
//
// Provenance fields are mandatory, not decorative: the product claim is
// "here is the filing that justifies this", so a record that cannot name its
// source URL and fetch time is not shippable.
type Envelope struct {
	// RecordID is a deterministic hash of (Source, Dataset, natural key). Stable
	// across re-runs so replays upsert rather than duplicate.
	RecordID string `json:"record_id"`
	Source   string `json:"source"`  // "ercot"
	Dataset  string `json:"dataset"` // "gis_large_gen"

	SourceURL   string    `json:"source_url"`
	ArtifactKey string    `json:"artifact_key,omitempty"` // raw bytes this came from
	FetchedAt   time.Time `json:"fetched_at"`
	// ObservedAt is the source's own notion of when the fact was true (report
	// publish date, filing date) — NOT when we fetched it. Diffing and
	// stage-change detection key off this.
	ObservedAt time.Time `json:"observed_at"`
	// ContentHash of the payload, for change detection without full comparison.
	ContentHash string `json:"content_hash"`
	// SchemaVersion lets parsers evolve without orphaning historical records.
	SchemaVersion int `json:"schema_version"`

	// Payload is the source-specific record body.
	//
	// It is deliberately untyped so the envelope can stay uniform, but that
	// costs a guarantee worth stating: ContentHash and RecordID are computed
	// over the marshalled payload, and the same data marshalled once as a
	// struct and once as a map[string]any produces different JSON and therefore
	// a different hash. A source MUST use exactly one concrete payload type per
	// dataset, or replays will emit "changed" records that did not change.
	Payload any `json:"payload"`
}

// Crawler is implemented once per source dataset. Implementations must be
// stateless and safe for concurrent use: Lambda will run many copies.
type Crawler interface {
	// Name is the registry key, e.g. "ercot.gis".
	Name() string
	// Handle executes one Job. Implementations dispatch on job.Kind.
	//
	// Contract: Handle must be idempotent. Running the same Job twice must not
	// duplicate records, and must not re-download an artifact whose content
	// hash is already stored unless force=true is set in Params.
	Handle(ctx context.Context, job Job, deps Deps) (Result, error)
	// Seeds returns the jobs that start a full crawl of this source, used by
	// the scheduler and by `crawlctl seed`.
	Seeds() []Job
}

// Deps is the injected environment. Swapping the implementations behind these
// interfaces is the entire local-vs-AWS difference.
type Deps struct {
	HTTP  HTTPClient
	Store ObjectStore
	Queue Queue
	State StateStore
	Clock Clock
	Log   Logger
}

// HTTPClient is a polite, rate-limited, conditional-request-aware client.
// Crawlers must not construct their own — politeness is enforced here, not
// per-source, so it cannot be forgotten.
type HTTPClient interface {
	// Do performs a request. The implementation is responsible for: per-host
	// rate limiting, retry with exponential backoff and jitter on 5xx/429,
	// setting a descriptive User-Agent (SEC EDGAR rejects requests without
	// one), and attaching If-None-Match / If-Modified-Since from StateStore.
	Do(ctx context.Context, req Request) (*Response, error)
}

// Request is a transport-agnostic HTTP request description.
type Request struct {
	Method  string
	URL     string
	Headers map[string]string
	Body    []byte
	// FormValues, when non-nil, is encoded as application/x-www-form-urlencoded.
	// Needed for TCEQ's ColdFusion endpoints, which are POST-only.
	FormValues map[string]string
	// ConditionalKey opts this request into ETag/Last-Modified caching keyed by
	// this string (defaults to URL). Empty disables conditional requests.
	ConditionalKey string
	// AllowRobotsDisallowed must be explicitly set to fetch a path robots.txt
	// disallows for our user-agent. Default false: the fetcher refuses.
	AllowRobotsDisallowed bool
}

// Response carries the result of a fetch.
type Response struct {
	StatusCode  int
	Headers     map[string]string
	Body        []byte
	NotModified bool // true on 304
	FinalURL    string
	FetchedAt   time.Time
}

// ObjectStore is a flat key/value blob store. The key layout is identical
// locally and in S3 so that `aws s3 sync ./data s3://bucket` is a complete
// migration with no transformation step. See docs/ARCHITECTURE.md for layout.
type ObjectStore interface {
	Put(ctx context.Context, key string, r io.Reader, meta map[string]string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// Meta returns the metadata stored alongside key by Put. Without this the
	// meta map passed to Put would be write-only through the contract, which
	// makes it useless for the thing it exists for: recording the source URL and
	// fetch time on a raw artifact so a parse job can reconstruct provenance
	// without re-deriving it.
	Meta(ctx context.Context, key string) (map[string]string, error)
	Exists(ctx context.Context, key string) (bool, error)
	List(ctx context.Context, prefix string) ([]string, error)
}

// Queue decouples discovery from fetching. Locally this is a durable on-disk
// spool; in AWS it is SQS and Receive/Delete are unused because Lambda is
// push-driven.
type Queue interface {
	Enqueue(ctx context.Context, jobs []Job) error
	// Receive returns up to max jobs. Used only by the local runner.
	Receive(ctx context.Context, max int) ([]Message, error)
	// Delete acknowledges successful processing.
	Delete(ctx context.Context, m Message) error
	// Extend renews the visibility timeout for a long-running job.
	Extend(ctx context.Context, m Message, d time.Duration) error
}

// Message is a queued Job plus the handle needed to acknowledge it.
type Message struct {
	Job    Job
	Handle string
}

// StateStore holds small, hot metadata: conditional-request validators and
// dedupe markers. Local implementation is SQLite (pure-Go driver, no cgo, so
// the same binary cross-compiles for Lambda); AWS is DynamoDB.
type StateStore interface {
	// GetValidator returns the stored ETag/Last-Modified for a conditional key.
	GetValidator(ctx context.Context, key string) (Validator, bool, error)
	PutValidator(ctx context.Context, key string, v Validator) error
	// Seen reports whether this dedupe key has been processed, and marks it if
	// not. Must be atomic — two concurrent Lambdas will race here.
	Seen(ctx context.Context, key string, ttl time.Duration) (bool, error)
	// Unsee releases a claim taken by Seen. Required because Seen marks work as
	// done *before* it is done: a worker that claims a key and then fails would
	// otherwise skip that work entirely until the TTL lapses, silently losing a
	// record. Callers must Unsee on any error path after a successful claim.
	Unsee(ctx context.Context, key string) error
	// Checkpoint stores arbitrary per-source cursor state (last filing date,
	// max agreement number) as opaque JSON.
	GetCheckpoint(ctx context.Context, source string) ([]byte, error)
	PutCheckpoint(ctx context.Context, source string, data []byte) error
}

// Validator holds HTTP conditional-request state.
type Validator struct {
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	ContentHash  string    `json:"content_hash,omitempty"`
	FetchedAt    time.Time `json:"fetched_at"`
}

// Clock is injected so tests are deterministic and never sleep on wall time.
type Clock interface {
	Now() time.Time
	Since(time.Time) time.Duration
}

// Logger is a minimal structured-logging seam (satisfied by slog).
type Logger interface {
	Debug(msg string, args ...any)
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
	With(args ...any) Logger
}

// Registry maps source names to Crawler implementations. The Lambda handler and
// the local CLI both resolve work through it, so adding a source is a
// registration, never a change to the worker.
type Registry interface {
	Register(c Crawler)
	Get(name string) (Crawler, bool)
	Names() []string
	// AllSeeds returns seed jobs across every registered crawler.
	AllSeeds() []Job
}
