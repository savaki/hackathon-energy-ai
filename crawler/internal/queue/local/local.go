// Package local implements core.Queue as a durable on-disk spool: the local
// stand-in for SQS.
//
// Every job is a file. Nothing lives only in memory, so killing the runner
// mid-crawl and starting it again resumes exactly where it left off — the same
// property SQS gives for free and the reason a channel-based queue would not
// be a faithful local substitute.
//
// # Visibility timeouts
//
// Receive leases a job rather than removing it. The lease lasts
// Options.VisibilityTimeout; if Delete is not called before it elapses the job
// becomes visible again and is redelivered, exactly as an unacknowledged SQS
// message would be. Extend renews a lease for work that is legitimately slow.
// Time comes from an injected core.Clock, so tests advance a fake clock instead
// of sleeping.
//
// # Priority
//
// Job.Priority is honoured: higher priority is delivered first, ties broken by
// enqueue order. SQS has no such feature — the AWS equivalent is one queue per
// priority class with its own reserved concurrency, which is also how
// docs/ARCHITECTURE.md says rate-limit domains should be separated. Code that
// depends on strict priority ordering will therefore behave differently in AWS;
// treat priority as a local scheduling hint, not a guarantee.
//
// # Dead letters
//
// A job redelivered Options.MaxAttempts times without being deleted is moved to
// a dead-letter spool instead of looping forever, mirroring an SQS redrive
// policy.
package local

import (
	"container/heap"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/logging"
)

const (
	// DefaultRoot is the spool directory used when Options.Root is empty.
	//
	// It sits outside ./data deliberately: ./data is what `aws s3 sync` uploads
	// to the artifact bucket, and a local work queue has no business there —
	// SQS replaces it in AWS.
	DefaultRoot = "./var/queue"

	// DefaultVisibilityTimeout matches the SQS default, so a job that behaves
	// locally behaves the same way in AWS.
	DefaultVisibilityTimeout = 30 * time.Second

	// DefaultMaxAttempts is the number of deliveries a job gets before it is
	// dead-lettered. It is the maxReceiveCount of the equivalent SQS redrive
	// policy.
	DefaultMaxAttempts = 5

	jobsDir = "jobs"
	deadDir = "dead"

	tempSuffix = ".tmp"
	fileSuffix = ".json"
)

var (
	// ErrUnknownHandle is returned by Delete and Extend when the handle does
	// not name a live lease. That means one of three things: the job was
	// already deleted, the lease expired and the job was redelivered to someone
	// else, or the handle is from a previous process. In all three the caller
	// no longer owns the job and must not treat its work as acknowledged.
	ErrUnknownHandle = errors.New("queue/local: unknown or expired message handle")

	// ErrInvalidJob is returned by Enqueue for a job that cannot be identified
	// or dispatched — one with no Source or no Kind.
	ErrInvalidJob = errors.New("queue/local: invalid job")

	// ErrClosed is returned once Close has been called.
	ErrClosed = errors.New("queue/local: queue is closed")
)

// Options configures New. The zero value is valid and uses the defaults.
type Options struct {
	// Root is the spool directory. Empty means DefaultRoot.
	Root string
	// VisibilityTimeout is how long a Receive lease lasts. Zero means
	// DefaultVisibilityTimeout.
	VisibilityTimeout time.Duration
	// MaxAttempts is how many times a job may be delivered before it is
	// dead-lettered. Zero means DefaultMaxAttempts; a negative value disables
	// dead-lettering entirely (jobs are redelivered forever).
	MaxAttempts int
	// Clock supplies "now" for lease arithmetic. Nil means the real clock.
	Clock core.Clock
	// Log receives warnings about quarantined spool files. Nil means discard.
	Log core.Logger
	// DedupeOnEnqueue drops an Enqueue whose Job.ID is already in the spool.
	//
	// Default false, matching standard SQS, which does not deduplicate. The
	// fidelity argument wins here: if the local queue silently collapses
	// duplicates, then a crawler whose Handle is not genuinely idempotent passes
	// every local test and fails only in production, where at-least-once
	// delivery is guaranteed rather than incidental. Local runs should exercise
	// the same duplicate paths AWS will.
	//
	// Set true only as a local convenience when a repeated discovery fan-out
	// would otherwise bloat the spool during development.
	DedupeOnEnqueue bool
}

// Queue is a durable, priority-aware core.Queue backed by a directory of job
// files. It is safe for concurrent use: many worker goroutines may Receive and
// Delete simultaneously, and a job is leased to at most one of them at a time.
//
// Two deliberate limits, neither of which applies to the SQS implementation
// this stands in for:
//
//   - The spool index is held in memory, so the practical ceiling is the number
//     of jobs that fit in RAM — hundreds of thousands, not the unbounded backlog
//     SQS absorbs.
//   - One mutex covers both the index and the spool files, so operations
//     serialise around a small file write. That is the right trade for a local
//     runner with a handful of worker goroutines and it keeps the durability
//     argument simple; it is not built for high throughput.
type Queue struct {
	root       *os.Root
	path       string
	clk        core.Clock
	log        core.Logger
	visibility time.Duration
	maxAttempt int
	dedupe     bool

	mu       sync.Mutex
	closed   bool
	seq      uint64
	byHandle map[string]*entry
	// dedupeIndex answers one question — "is this Job.ID already in the spool?"
	// — and exists solely to serve Options.DedupeOnEnqueue. It is nil unless
	// dedupe is enabled, because when duplicates are admitted several live
	// entries share an ID and a map keyed by ID cannot represent them. Do not
	// reach for it as a general job lookup: q.byHandle is the index of record.
	dedupeIndex map[string]*entry
	available   entryHeap // visible, ordered by priority then enqueue order
	leased      entryHeap // in flight, ordered by lease expiry
	dead        int
}

// record is the on-disk representation of a spooled job.
type record struct {
	Seq uint64   `json:"seq"`
	Job core.Job `json:"job"`
	// Attempts counts deliveries, including the one in progress. It survives
	// restarts so a job that crashes the worker every time still reaches the
	// dead-letter spool.
	Attempts int `json:"attempts"`
	// VisibleAt is when the current lease expires. It is persisted for
	// diagnosis only: on load every job is made immediately visible, because
	// the process that held the lease is by definition gone.
	VisibleAt time.Time `json:"visible_at,omitzero"`
	// DeadAt and Reason are set only in the dead-letter spool.
	DeadAt time.Time `json:"dead_at,omitzero"`
	Reason string    `json:"reason,omitempty"`
}

// entry is the in-memory index of one spooled job.
type entry struct {
	rec    record
	file   string // file name within jobsDir
	handle string // current lease handle; empty when visible
	index  int    // position within its heap, or -1 when in neither
	// inLeased says which heap index refers to. Inferring it from the handle
	// would break the moment a lease is reclaimed but the handle not yet
	// cleared, and removing an entry from the wrong heap would corrupt both.
	inLeased bool
}

// pushAvailable makes e visible to the next Receive.
func (q *Queue) pushAvailable(e *entry) {
	e.inLeased = false
	heap.Push(&q.available, e)
}

// pushLeased records e as in flight until its lease expires.
func (q *Queue) pushLeased(e *entry) {
	e.inLeased = true
	heap.Push(&q.leased, e)
}

// New opens the spool at opts.Root, creating it if necessary, and recovers any
// jobs left behind by a previous process.
//
// Recovered jobs are all immediately visible: a lease belongs to a process that
// no longer exists, so holding one back would strand the job for a timeout that
// nobody is going to renew. Their attempt counts are preserved, so a job that
// kills its worker on every delivery still ends up dead-lettered rather than
// looping forever.
//
// Recovery applies the same duplicate rule as Enqueue. With
// Options.DedupeOnEnqueue set, duplicate spool files are quarantined; without
// it they are all restored, so a restart never changes which jobs run.
func New(opts Options) (*Queue, error) {
	root := opts.Root
	if root == "" {
		root = DefaultRoot
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("queue/local: resolve root %q: %w", root, err)
	}
	for _, dir := range []string{jobsDir, deadDir} {
		if err := os.MkdirAll(filepath.Join(abs, dir), 0o755); err != nil {
			return nil, fmt.Errorf("queue/local: create spool %q: %w", abs, err)
		}
	}
	r, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("queue/local: open spool %q: %w", abs, err)
	}

	q := &Queue{
		root:       r,
		path:       abs,
		clk:        clockOrReal(opts.Clock),
		log:        loggerOrDiscard(opts.Log),
		visibility: durationOrDefault(opts.VisibilityTimeout, DefaultVisibilityTimeout),
		maxAttempt: attemptsOrDefault(opts.MaxAttempts),
		dedupe:     opts.DedupeOnEnqueue,
		byHandle:   make(map[string]*entry),
	}
	if q.dedupe {
		q.dedupeIndex = make(map[string]*entry)
	}
	q.available.less = byPriorityThenSeq
	q.leased.less = byVisibleAt

	if err := q.recover(); err != nil {
		_ = r.Close()
		return nil, err
	}
	return q, nil
}

func clockOrReal(c core.Clock) core.Clock {
	if c == nil {
		return clock.Real()
	}
	return c
}

func loggerOrDiscard(l core.Logger) core.Logger {
	if l == nil {
		return logging.Discard()
	}
	return l
}

func durationOrDefault(d, fallback time.Duration) time.Duration {
	if d <= 0 {
		return fallback
	}
	return d
}

func attemptsOrDefault(n int) int {
	if n == 0 {
		return DefaultMaxAttempts
	}
	return n // negative disables dead-lettering
}

// Close releases the spool directory handle. The Queue is unusable afterwards.
// Jobs are unaffected: they are on disk, and a later process picks them up.
func (q *Queue) Close() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return nil
	}
	q.closed = true
	if err := q.root.Close(); err != nil {
		return fmt.Errorf("queue/local: close spool %q: %w", q.path, err)
	}
	return nil
}

// Path returns the absolute path of the spool directory.
func (q *Queue) Path() string { return q.path }

// Enqueue writes jobs to the spool, making them immediately visible.
//
// Duplicates are admitted by default: enqueueing the same Job.ID twice spools
// it twice and delivers it twice, because that is what standard SQS does. A
// crawler that is not genuinely idempotent must fail locally rather than only
// in production. Set Options.DedupeOnEnqueue to collapse duplicates instead.
//
// A job with an empty ID is given one derived from its source, kind and params,
// matching the deterministic-ID rule in docs/ARCHITECTURE.md, so that a job is
// always identifiable — for dedupe when it is enabled, and for logs and the run
// manifest either way.
func (q *Queue) Enqueue(ctx context.Context, jobs []core.Job) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrClosed
	}

	now := q.clk.Now()
	for i, job := range jobs {
		if job.Source == "" || job.Kind == "" {
			return fmt.Errorf("%w: jobs[%d] has empty Source or Kind", ErrInvalidJob, i)
		}
		if job.ID == "" {
			job.ID = DeriveID(job)
		}
		if q.dedupe {
			if _, dup := q.dedupeIndex[job.ID]; dup {
				q.log.Debug("queue/local: dropping duplicate job", "job_id", job.ID, "source", job.Source)
				continue
			}
		}
		if job.EnqueuedAt.IsZero() {
			job.EnqueuedAt = now
		}

		q.seq++
		e := &entry{
			rec:   record{Seq: q.seq, Job: job},
			file:  spoolName(q.seq, job.ID),
			index: -1,
		}
		if err := q.persist(e); err != nil {
			q.seq--
			return err
		}
		if q.dedupe {
			q.dedupeIndex[job.ID] = e
		}
		q.pushAvailable(e)
	}
	return nil
}

// Receive leases up to max visible jobs, highest priority first.
//
// Leases that have expired since the last call are reclaimed here rather than
// by a background goroutine, which keeps the whole implementation driven by the
// injected clock and therefore deterministic under test.
//
// The returned Message carries a Job whose Attempt field is the delivery count:
// 1 on first delivery, 2 on the first redelivery, and so on. A job that reaches
// Options.MaxAttempts deliveries is moved to the dead-letter spool during this
// call instead of being handed out again.
//
// On error the messages leased before the failure are still returned and are
// still valid: they are already persisted as leased, so dropping them would
// strand work until the visibility timeout elapsed.
func (q *Queue) Receive(ctx context.Context, max int) ([]core.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if max <= 0 {
		return nil, nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return nil, ErrClosed
	}

	now := q.clk.Now()
	q.reclaimExpired(now)

	msgs := make([]core.Message, 0, min(max, q.available.Len()))
	for len(msgs) < max && q.available.Len() > 0 {
		e := heap.Pop(&q.available).(*entry)

		e.rec.Attempts++
		if q.maxAttempt > 0 && e.rec.Attempts > q.maxAttempt {
			if err := q.deadLetter(e, fmt.Sprintf("exceeded %d delivery attempts without acknowledgement", q.maxAttempt)); err != nil {
				return msgs, err
			}
			continue
		}

		delete(q.byHandle, e.handle) // invalidate any previous lease
		e.handle = newHandle()
		e.rec.VisibleAt = now.Add(q.visibility)
		if err := q.persist(e); err != nil {
			// Put it back so the job is not lost to an unwritable disk.
			e.rec.Attempts--
			e.handle = ""
			q.pushAvailable(e)
			return msgs, err
		}

		q.byHandle[e.handle] = e
		q.pushLeased(e)

		job := e.rec.Job
		job.Attempt = e.rec.Attempts
		msgs = append(msgs, core.Message{Job: job, Handle: e.handle})
	}
	return msgs, nil
}

// Delete acknowledges a message, removing the job from the spool permanently.
//
// A handle stays valid until the job is redelivered, not merely until its lease
// expires — the same rule SQS applies to receipt handles. A worker that
// overruns its visibility timeout but finishes before anyone else picks the job
// up can therefore still acknowledge it.
//
// Once the job has been redelivered the handle is dead and Delete returns
// ErrUnknownHandle. That is not a benign condition: another worker is now doing,
// or has already done, the same work, so the caller's own result may be a
// duplicate and must be treated as such.
func (q *Queue) Delete(ctx context.Context, m core.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrClosed
	}

	q.reclaimExpired(q.clk.Now())

	e, ok := q.byHandle[m.Handle]
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownHandle, m.Handle)
	}
	if err := q.removeFile(jobsDir, e.file); err != nil {
		return err
	}
	q.forget(e)
	return nil
}

// Extend renews the lease on a message for a further d from now, for work that
// is legitimately slower than the visibility timeout.
//
// A d of zero returns the job to the queue immediately, the same trick as
// ChangeMessageVisibility(0) in SQS.
//
// It returns ErrUnknownHandle once the lease has lapsed. Unlike Delete, an
// expired lease cannot be renewed: the job is visible again and any Receive may
// hand it to another worker, so pretending the caller still holds it would
// promise exclusivity the queue can no longer provide.
func (q *Queue) Extend(ctx context.Context, m core.Message, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d < 0 {
		return fmt.Errorf("queue/local: extend %q: negative duration %v", m.Handle, d)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrClosed
	}

	now := q.clk.Now()
	q.reclaimExpired(now)

	e, ok := q.byHandle[m.Handle]
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownHandle, m.Handle)
	}
	if !e.inLeased {
		// The lease lapsed and the job is queued again. heap.Fix here would
		// index the leased heap with a position in the available heap and
		// corrupt both.
		return fmt.Errorf("%w: %q (lease expired)", ErrUnknownHandle, m.Handle)
	}
	e.rec.VisibleAt = now.Add(d)
	heap.Fix(&q.leased, e.index)
	return q.persist(e)
}

// Stats reports the size of the spool: jobs waiting, jobs currently leased, and
// jobs dead-lettered since the spool was created.
type Stats struct {
	// Pending is the number of jobs a Receive would be willing to hand out,
	// including jobs whose lease has already lapsed.
	Pending int
	// Leased is the number of jobs currently held by a worker under a live
	// lease.
	Leased int
	// Dead is the number of jobs in the dead-letter spool.
	Dead int
}

// Stats returns a snapshot of the spool's occupancy. Leases that have already
// expired count as pending, because that is what the next Receive will see.
func (q *Queue) Stats() Stats {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.reclaimExpired(q.clk.Now())
	return Stats{
		Pending: q.available.Len(),
		Leased:  q.leased.Len(),
		Dead:    q.dead,
	}
}

// DeadJob is a job that exhausted its delivery attempts, as recorded in the
// dead-letter spool.
type DeadJob struct {
	// Job is the job as enqueued.
	Job core.Job
	// Attempts is how many deliveries it had received when it was retired.
	Attempts int
	// DeadAt is when it was moved to the dead-letter spool.
	DeadAt time.Time
	// Reason is a human-readable explanation for the run manifest.
	Reason string
}

// DeadJobs reads the dead-letter spool, oldest first. Intended for
// `crawlctl inspect`: a job that lands here needs a human, since by definition
// retrying did not help.
func (q *Queue) DeadJobs(ctx context.Context) ([]DeadJob, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return nil, ErrClosed
	}

	names, err := q.spoolFiles(deadDir)
	if err != nil {
		return nil, err
	}
	out := make([]DeadJob, 0, len(names))
	for _, name := range names {
		rec, err := q.readRecord(deadDir, name)
		if err != nil {
			q.log.Warn("queue/local: skipping unreadable dead-letter file", "file", name, "error", err)
			continue
		}
		out = append(out, DeadJob{Job: rec.Job, Attempts: rec.Attempts, DeadAt: rec.DeadAt, Reason: rec.Reason})
	}
	return out, nil
}

// DeriveID returns the deterministic job ID for a job that does not carry one:
// a hash of source, kind and params, per the idempotency rule in
// docs/ARCHITECTURE.md. Two jobs asking for the same work get the same ID.
func DeriveID(job core.Job) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00", job.Source, job.Kind)
	keys := make([]string, 0, len(job.Params))
	for k := range job.Params {
		keys = append(keys, k)
	}
	slices.Sort(keys) // map iteration order must not change the ID
	for _, k := range keys {
		fmt.Fprintf(h, "%s\x00%s\x00", k, job.Params[k])
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// reclaimExpired makes every lease that has run out visible again. The caller
// must hold q.mu.
func (q *Queue) reclaimExpired(now time.Time) {
	for q.leased.Len() > 0 {
		e := q.leased.items[0]
		if e.rec.VisibleAt.After(now) {
			break // the heap is ordered by expiry, so nothing later has expired
		}
		heap.Pop(&q.leased)
		q.log.Debug("queue/local: lease expired, job is visible again",
			"job_id", e.rec.Job.ID, "attempts", e.rec.Attempts)
		q.pushAvailable(e)
	}
}

// deadLetter moves e to the dead-letter spool. The caller must hold q.mu and
// must have already removed e from the available heap.
func (q *Queue) deadLetter(e *entry, reason string) error {
	rec := e.rec
	rec.DeadAt = q.clk.Now()
	rec.Reason = reason
	rec.VisibleAt = time.Time{}

	if err := q.writeRecord(deadDir, e.file, rec); err != nil {
		return err
	}
	if err := q.removeFile(jobsDir, e.file); err != nil {
		return err
	}
	q.forget(e)
	q.dead++
	q.log.Warn("queue/local: job dead-lettered",
		"job_id", rec.Job.ID, "source", rec.Job.Source, "attempts", rec.Attempts, "reason", reason)
	return nil
}

// forget drops every in-memory reference to e. The caller must hold q.mu.
func (q *Queue) forget(e *entry) {
	if e.index >= 0 {
		if e.inLeased {
			heap.Remove(&q.leased, e.index)
		} else {
			heap.Remove(&q.available, e.index)
		}
	}
	delete(q.byHandle, e.handle)
	if q.dedupe {
		delete(q.dedupeIndex, e.rec.Job.ID)
	}
	e.handle = ""
}

// recover rebuilds the in-memory index from the spool directory.
func (q *Queue) recover() error {
	names, err := q.spoolFiles(jobsDir)
	if err != nil {
		return err
	}
	if q.dead, err = q.countFiles(deadDir); err != nil {
		return err
	}

	for _, name := range names {
		rec, err := q.readRecord(jobsDir, name)
		if err != nil {
			// A corrupt file must not wedge startup forever, and must not be
			// silently deleted either: quarantine it where a human can look.
			q.log.Warn("queue/local: quarantining unreadable spool file", "file", name, "error", err)
			if qErr := q.quarantine(name); qErr != nil {
				return qErr
			}
			continue
		}
		// Reload must apply the same rule the live path does. Quarantining
		// duplicates unconditionally would mean a restart silently discarded
		// jobs that Enqueue had admitted, so a crash would change the work
		// that gets done.
		if q.dedupe {
			if _, dup := q.dedupeIndex[rec.Job.ID]; dup {
				q.log.Warn("queue/local: quarantining duplicate spool file", "file", name, "job_id", rec.Job.ID)
				if qErr := q.quarantine(name); qErr != nil {
					return qErr
				}
				continue
			}
		}

		rec.VisibleAt = time.Time{} // the process that held the lease is gone
		e := &entry{rec: rec, file: name, index: -1}
		if q.dedupe {
			q.dedupeIndex[rec.Job.ID] = e
		}
		q.pushAvailable(e)
		q.seq = max(q.seq, rec.Seq)
	}
	return nil
}

// quarantine moves an unusable spool file into the dead-letter directory
// verbatim, without attempting to interpret it.
func (q *Queue) quarantine(name string) error {
	if err := q.root.Rename(path.Join(jobsDir, name), path.Join(deadDir, name)); err != nil {
		return fmt.Errorf("queue/local: quarantine %q: %w", name, err)
	}
	q.dead++
	return nil
}

// spoolFiles lists the job files in dir, in lexical (that is, sequence) order.
func (q *Queue) spoolFiles(dir string) ([]string, error) {
	entries, err := fs.ReadDir(q.root.FS(), dir)
	if err != nil {
		return nil, fmt.Errorf("queue/local: read spool %q: %w", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), fileSuffix) {
			continue // skip subdirectories and abandoned .tmp files
		}
		names = append(names, de.Name())
	}
	slices.Sort(names)
	return names, nil
}

func (q *Queue) countFiles(dir string) (int, error) {
	names, err := q.spoolFiles(dir)
	return len(names), err
}

func (q *Queue) readRecord(dir, name string) (record, error) {
	b, err := q.root.ReadFile(path.Join(dir, name))
	if err != nil {
		return record{}, fmt.Errorf("queue/local: read %q: %w", name, err)
	}
	var rec record
	if err := json.Unmarshal(b, &rec); err != nil {
		return record{}, fmt.Errorf("queue/local: parse %q: %w", name, err)
	}
	if rec.Job.ID == "" || rec.Job.Source == "" || rec.Job.Kind == "" {
		return record{}, fmt.Errorf("queue/local: %q: incomplete job record", name)
	}
	return rec, nil
}

// persist writes e's current state to the job spool.
func (q *Queue) persist(e *entry) error { return q.writeRecord(jobsDir, e.file, e.rec) }

// writeRecord serialises rec into dir/name atomically: a crash leaves either
// the previous state or the new one, never a half-written job that would fail
// to parse on the next start.
func (q *Queue) writeRecord(dir, name string, rec record) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("queue/local: encode job %q: %w", rec.Job.ID, err)
	}
	return q.writeAtomic(path.Join(dir, name), append(b, '\n'))
}

// writeAtomic writes data to name via a temporary file and a rename.
//
// This duplicates a few lines of internal/store/local on purpose: the queue and
// the object store are independent seams, and coupling the work list to the
// artifact store so that one of them could not be replaced without the other
// would be a worse trade than twenty lines.
func (q *Queue) writeAtomic(name string, data []byte) (err error) {
	tmp := name + "." + rand.Text() + tempSuffix
	f, ferr := q.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if ferr != nil {
		return fmt.Errorf("queue/local: create %q: %w", tmp, ferr)
	}

	published := false
	defer func() {
		if !published {
			_ = f.Close()
			if rmErr := q.root.Remove(tmp); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) && err == nil {
				err = fmt.Errorf("queue/local: remove %q: %w", tmp, rmErr)
			}
		}
	}()

	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("queue/local: write %q: %w", tmp, err)
	}
	// A queue that loses acknowledged state on power failure redelivers work
	// that already ran, so the fsync is not optional.
	if err := f.Sync(); err != nil {
		return fmt.Errorf("queue/local: sync %q: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("queue/local: close %q: %w", tmp, err)
	}
	published = true
	if err := q.root.Rename(tmp, name); err != nil {
		_ = q.root.Remove(tmp)
		return fmt.Errorf("queue/local: publish %q: %w", name, err)
	}
	return nil
}

func (q *Queue) removeFile(dir, name string) error {
	if err := q.root.Remove(path.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("queue/local: remove %q: %w", name, err)
	}
	return nil
}

// spoolName builds a file name that sorts in enqueue order and stays readable:
// the sequence number, then a short hash of the job ID so that names are
// filesystem-safe whatever the ID contains.
func spoolName(seq uint64, jobID string) string {
	sum := sha256.Sum256([]byte(jobID))
	return fmt.Sprintf("%020d-%s%s", seq, hex.EncodeToString(sum[:6]), fileSuffix)
}

// newHandle returns an unguessable, unique lease handle. Uniqueness is what
// makes a stale handle detectable: a redelivered job gets a new one, so the
// previous holder's Delete is refused instead of acknowledging work it no
// longer owns.
func newHandle() string { return rand.Text() }

// entryHeap is a binary heap of entries whose ordering is supplied by less. It
// keeps each entry's index up to date so that heap.Remove and heap.Fix can
// operate on an arbitrary entry in O(log n) — the queue removes from the middle
// on every Delete.
type entryHeap struct {
	items []*entry
	less  func(a, b *entry) bool
}

// Len implements heap.Interface.
func (h *entryHeap) Len() int { return len(h.items) }

// Less implements heap.Interface, delegating to the ordering this heap was
// built with.
func (h *entryHeap) Less(i, j int) bool { return h.less(h.items[i], h.items[j]) }

// Swap implements heap.Interface, keeping both entries' cached indices correct.
func (h *entryHeap) Swap(i, j int) {
	h.items[i], h.items[j] = h.items[j], h.items[i]
	h.items[i].index = i
	h.items[j].index = j
}

// Push implements heap.Interface.
func (h *entryHeap) Push(x any) {
	e := x.(*entry)
	e.index = len(h.items)
	h.items = append(h.items, e)
}

// Pop implements heap.Interface.
func (h *entryHeap) Pop() any {
	n := len(h.items)
	e := h.items[n-1]
	h.items[n-1] = nil // let the entry be collected once it is dropped
	h.items = h.items[:n-1]
	e.index = -1
	return e
}

// byPriorityThenSeq orders visible jobs: higher priority first, then oldest
// first, so equal-priority work is FIFO.
func byPriorityThenSeq(a, b *entry) bool {
	if a.rec.Job.Priority != b.rec.Job.Priority {
		return a.rec.Job.Priority > b.rec.Job.Priority
	}
	return a.rec.Seq < b.rec.Seq
}

// byVisibleAt orders leases by expiry, so the next one to reclaim is at the
// root of the heap.
func byVisibleAt(a, b *entry) bool { return a.rec.VisibleAt.Before(b.rec.VisibleAt) }

// Compile-time proof that the implementation satisfies the contract.
var _ core.Queue = (*Queue)(nil)
