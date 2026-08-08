package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	queuelocal "github.com/matt/energy-crawler/internal/queue/local"
)

// Defaults for `crawlctl run`.
const (
	// defaultWorkers is a polite starting point. The queue serialises around a
	// single mutex and SQLite around a single connection, so more workers buys
	// less than it looks like it should; the real throughput limit is the
	// per-host rate limiter in internal/fetch.
	defaultWorkers = 4
	// defaultGrace is how long in-flight jobs get to finish after an interrupt
	// before their context is cancelled. Longer than a typical parse, shorter
	// than the queue's 30s visibility timeout, so an abandoned job is
	// redelivered rather than lost.
	defaultGrace = 20 * time.Second
	// idleTick is how long the dispatcher waits before re-polling an empty
	// queue while workers are still busy. Small enough to feel instant, large
	// enough not to spin a core.
	idleTick = 25 * time.Millisecond
)

// jobFailure records one job that did not succeed.
type jobFailure struct {
	Source string `json:"source"`
	Kind   string `json:"kind"`
	JobID  string `json:"job_id"`
	Error  string `json:"error"`
}

// runReport summarises a drain, and is the --json output shape.
type runReport struct {
	// Sources are the source names this run was willing to execute.
	Sources []string `json:"sources"`
	// Dispatched is how many jobs were handed to a worker.
	Dispatched int `json:"dispatched"`
	// Succeeded, Failed and NotModified partition Dispatched.
	Succeeded   int `json:"succeeded"`
	Failed      int `json:"failed"`
	NotModified int `json:"not_modified"`
	// Records is the total core.Result.RecordCount across successful jobs.
	Records int `json:"records"`
	// Enqueued is how many follow-on jobs the run added to the queue.
	Enqueued int `json:"enqueued"`
	// Held counts jobs found in the queue that this run was not willing to
	// execute. They are returned to the queue, not discarded.
	Held int `json:"held"`
	// HeldBySource explains what was left behind and why.
	HeldBySource map[string]string `json:"held_by_source,omitempty"`
	// Skipped lists sources excluded before the queue was even read.
	Skipped []skippedSource `json:"skipped,omitempty"`
	// Interrupted reports that the run stopped on a signal rather than by
	// draining the queue.
	Interrupted bool `json:"interrupted"`
	// LimitReached reports that --max-jobs stopped the run.
	LimitReached bool `json:"limit_reached"`
	// Failures names the jobs that errored, so a run summary is actionable
	// without trawling the log.
	Failures []jobFailure `json:"failures,omitempty"`
}

// runRun implements `crawlctl run`.
func runRun(ctx context.Context, a *app, args []string) error {
	fs := a.newFlagSet("run")
	var (
		source     = fs.String("source", "", "run only jobs for this source")
		restricted = fs.Bool("include-restricted", false, "allow a robots-restricted source, which must also be named with --source")
		workers    = fs.Int("workers", defaultWorkers, "number of concurrent workers")
		maxJobs    = fs.Int("max-jobs", 0, "stop after this many jobs (0 means drain the queue)")
		grace      = fs.Duration("grace", defaultGrace, "how long in-flight jobs may run after an interrupt")
	)
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: crawlctl run [flags]\n\n"+
			"Drain the queue with a worker pool until it is empty or --max-jobs is hit.\n"+
			"This is the local equivalent of Lambda consuming SQS.\n\n"+
			"On SIGINT the run stops accepting new jobs, lets in-flight jobs finish\n"+
			"within --grace, and exits; anything unfinished keeps its place in the\n"+
			"queue because its lease simply expires.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageErrorf("run takes no positional arguments, got %q", fs.Args())
	}
	if *workers < 1 {
		return usageErrorf("--workers must be at least 1, got %d", *workers)
	}
	if *maxJobs < 0 {
		return usageErrorf("--max-jobs must not be negative, got %d", *maxJobs)
	}
	if *grace < 0 {
		return usageErrorf("--grace must not be negative, got %v", *grace)
	}

	// Validated before anything is opened, so a typo in a global flag reports
	// itself immediately rather than after a crawl has started.
	if err := a.global.validate(); err != nil {
		return err
	}

	reg, err := a.registry()
	if err != nil {
		return err
	}
	sel, err := selectSources(reg, sourceSelection{Source: *source, IncludeRestricted: *restricted})
	if err != nil {
		return err
	}
	reportSkips(a.stderr, sel.Skipped)
	reportIncludedRestricted(a.stderr, sel)
	if len(sel.Included) == 0 {
		return fmt.Errorf("no sources selected; every candidate was excluded (see the messages above)")
	}
	a.warnAboutUserAgent()

	b, err := a.openBackend(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = b.Close() }()

	report, err := drain(ctx, drainOptions{
		Registry:  reg,
		Queue:     b.Queue,
		Deps:      b.Deps(),
		Selection: sel,
		Workers:   *workers,
		MaxJobs:   *maxJobs,
		Grace:     *grace,
		Log:       b.Log,
		Stderr:    a.stderr,
		// A second interrupt should kill the process. signal.NotifyContext
		// swallows every signal after the first, so the default disposition is
		// restored here to give the operator a way out of a wedged job.
		OnShutdown: func() {
			signal.Reset(os.Interrupt, syscall.SIGTERM)
			fmt.Fprintf(a.stderr, "crawlctl: interrupt received; finishing in-flight jobs "+
				"(up to %v). Interrupt again to abort immediately.\n", *grace)
		},
	})
	if err != nil {
		return err
	}

	if a.global.JSON {
		if err := a.emitJSON(report); err != nil {
			return err
		}
	} else {
		writeRunSummary(a.stdout, report)
	}
	if report.Failed > 0 {
		return fmt.Errorf("%d job(s) failed; they stay in the queue and will be redelivered", report.Failed)
	}
	return nil
}

// writeRunSummary renders the human-readable run report.
func writeRunSummary(w io.Writer, r runReport) {
	fmt.Fprintf(w, "dispatched %d job(s): %d ok, %d not-modified, %d failed\n",
		r.Dispatched, r.Succeeded, r.NotModified, r.Failed)
	fmt.Fprintf(w, "records emitted: %d · follow-on jobs enqueued: %d\n", r.Records, r.Enqueued)
	if r.Held > 0 {
		fmt.Fprintf(w, "left in queue for other runs: %d job(s)\n", r.Held)
		names := make([]string, 0, len(r.HeldBySource))
		for name := range r.HeldBySource {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			fmt.Fprintf(w, "  %s: %s\n", name, r.HeldBySource[name])
		}
	}
	for _, f := range r.Failures {
		fmt.Fprintf(w, "FAILED %s %s (%s): %s\n", f.Source, f.Kind, f.JobID, f.Error)
	}
	switch {
	case r.Interrupted:
		fmt.Fprintln(w, "stopped: interrupted")
	case r.LimitReached:
		fmt.Fprintln(w, "stopped: --max-jobs reached")
	default:
		fmt.Fprintln(w, "stopped: queue drained")
	}
}

// drainOptions configures drain. It exists so the worker pool is testable
// without a process, a signal, or a command line.
type drainOptions struct {
	// Registry resolves a job's Source to a crawler.
	Registry core.Registry
	// Queue is the work list to drain.
	Queue core.Queue
	// Deps is the environment crawlers run against.
	Deps core.Deps
	// Selection decides which sources this run will execute. A job for any
	// other source is returned to the queue untouched.
	Selection selection
	// Workers is the pool size. Must be at least 1.
	Workers int
	// MaxJobs stops the run after this many dispatches. Zero means no limit.
	MaxJobs int
	// Grace is how long in-flight jobs may continue after shutdown begins.
	Grace time.Duration
	// Log receives per-job detail.
	Log core.Logger
	// Stderr receives operator-facing notices.
	Stderr io.Writer
	// OnShutdown runs once, when shutdown begins. Optional.
	OnShutdown func()
}

// drain runs the worker pool until the queue is empty, --max-jobs is reached,
// or ctx is cancelled.
//
// # Shutdown
//
// Cancelling ctx (SIGINT, in the CLI) stops the dispatcher from leasing new
// work but does not cancel work already in flight: those jobs keep a context
// derived with context.WithoutCancel and get up to Grace to finish, so an
// artifact that has been fetched still gets written and acknowledged. A job
// that outlives Grace is abandoned mid-flight; its lease then expires and the
// queue redelivers it, which is the same outcome as a worker crashing and is
// why Grace is shorter than the visibility timeout.
//
// # Ineligible jobs
//
// A job whose source this run will not execute is held under its lease for the
// duration of the run and released at the end, rather than being returned
// immediately. Returning it immediately would make it visible again at once and
// the dispatcher would lease it again, forever. Holding it also lets the
// dispatcher see what is behind it.
func drain(ctx context.Context, opts drainOptions) (runReport, error) {
	if opts.Workers < 1 {
		return runReport{}, fmt.Errorf("drain: Workers must be at least 1, got %d", opts.Workers)
	}
	if opts.Queue == nil || opts.Registry == nil {
		return runReport{}, errors.New("drain: Queue and Registry are required")
	}
	log := opts.Log
	if log == nil {
		log = discardLogger{}
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}

	// Queue operations and in-flight jobs must survive the interrupt that stops
	// the dispatcher, or a Ctrl-C would strand a finished job unacknowledged.
	jobCtx, cancelJobs := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelJobs()

	d := &drainer{
		opts:   opts,
		log:    log,
		stderr: stderr,
		jobCtx: jobCtx,
		// Handing a declined job back must not itself be cancellable: if the
		// grace period has just cancelled jobCtx, releasing is exactly the
		// work that still has to happen.
		releaseCtx: context.WithoutCancel(jobCtx),
		held:       make(map[string]core.Message),
		report:     runReport{Sources: opts.Selection.Names(), Skipped: opts.Selection.Skipped},
	}

	finished := make(chan struct{})
	go d.watchShutdown(ctx, cancelJobs, finished)

	d.dispatch(ctx)
	close(finished)

	d.releaseHeld()
	d.report.Interrupted = ctx.Err() != nil
	return d.report, nil
}

// drainer holds the mutable state of one drain.
type drainer struct {
	opts       drainOptions
	log        core.Logger
	stderr     io.Writer
	jobCtx     context.Context
	releaseCtx context.Context

	mu       sync.Mutex
	report   runReport
	held     map[string]core.Message // job ID -> the message holding its lease
	inflight int
}

// watchShutdown gives in-flight jobs a grace period once ctx is cancelled, then
// cancels their context so a wedged job cannot hold the process open.
func (d *drainer) watchShutdown(ctx context.Context, cancelJobs context.CancelFunc, finished <-chan struct{}) {
	select {
	case <-finished:
		return
	case <-ctx.Done():
	}
	if d.opts.OnShutdown != nil {
		d.opts.OnShutdown()
	}
	timer := time.NewTimer(d.opts.Grace)
	defer timer.Stop()
	select {
	case <-finished:
	case <-timer.C:
		fmt.Fprintf(d.stderr, "crawlctl: grace period (%v) elapsed; abandoning in-flight jobs. "+
			"Their leases will expire and the queue will redeliver them.\n", d.opts.Grace)
		cancelJobs()
	}
}

// dispatch is the lease-and-hand-out loop. It runs on the calling goroutine and
// returns once the pool has finished.
func (d *drainer) dispatch(ctx context.Context) {
	jobs := make(chan core.Message)
	var wg sync.WaitGroup
	for range d.opts.Workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for m := range jobs {
				d.handle(m)
			}
		}()
	}
	defer func() {
		close(jobs)
		wg.Wait()
	}()

	batch := d.opts.Workers * 2

	for {
		if ctx.Err() != nil {
			return
		}
		if d.limitReached() {
			return
		}

		// A held message keeps its lease, so the queue will not offer it again
		// and the batch size does not have to make room for it.
		want := batch
		if d.opts.MaxJobs > 0 {
			if remaining := d.opts.MaxJobs - d.dispatched(); remaining < want {
				want = remaining
			}
		}
		if want < 1 {
			return
		}

		msgs, err := d.opts.Queue.Receive(d.jobCtx, want)
		if err != nil {
			if errors.Is(err, queuelocal.ErrClosed) || errors.Is(err, context.Canceled) {
				return
			}
			d.log.Error("crawlctl: receive failed", "error", err)
			fmt.Fprintf(d.stderr, "crawlctl: receive failed: %v\n", err)
			return
		}

		dispatched, allAlreadyHeld := 0, true
		for i, m := range msgs {
			if ctx.Err() != nil || d.limitReached() {
				// Every message still in this batch is leased and will not be
				// run. Park them so releaseHeld hands them back at the end of
				// the run instead of leaving them invisible until their lease
				// lapses.
				for _, rest := range msgs[i:] {
					d.park(rest)
				}
				break
			}
			reason, ok := d.eligible(m.Job)
			if !ok {
				if d.hold(m, reason) {
					allAlreadyHeld = false
				}
				continue
			}
			allAlreadyHeld = false
			d.beginJob()
			select {
			case jobs <- m:
				dispatched++
			case <-ctx.Done():
				// The pool is shutting down; park the lease rather than
				// holding a job nobody will run.
				d.endJob()
				d.park(m)
			}
		}

		if dispatched > 0 {
			continue
		}
		// Nothing was handed out this round. Stopping is only safe when no
		// worker could still enqueue follow-on work, and when the queue has
		// nothing left that this run has not already seen.
		if d.inflightCount() == 0 && (len(msgs) == 0 || allAlreadyHeld) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(idleTick):
		}
	}
}

// eligible reports whether this run will execute job, and why not if it will
// not.
func (d *drainer) eligible(job core.Job) (reason string, ok bool) {
	if _, found := d.opts.Registry.Get(job.Source); !found {
		return fmt.Sprintf("no crawler is registered under %q", job.Source), false
	}
	if !d.opts.Selection.Allows(job.Source) {
		if d.opts.Selection.Request.Source != "" {
			return fmt.Sprintf("this run is limited to %s", d.opts.Selection.Request.Source), false
		}
		return "excluded from this run (robots-restricted, or not selected)", false
	}
	return "", true
}

// park keeps a message's lease without judging it, so the dispatcher does not
// lease it again during this run and releaseHeld hands it back at the end.
// Used for messages a shutdown or --max-jobs left over, which are not policy
// decisions and so are counted but not narrated.
func (d *drainer) park(m core.Message) (isNew bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, seen := d.held[m.Job.ID]; seen {
		d.held[m.Job.ID] = m
		return false
	}
	d.held[m.Job.ID] = m
	d.report.Held++
	return true
}

// hold parks a message and, the first time a source is held, says on stderr
// what is being left behind and why.
//
// The message is deliberate. A source excluded from a run and a source with no
// work produce the same empty output otherwise, and this project treats that
// ambiguity as a defect rather than a cosmetic issue.
func (d *drainer) hold(m core.Message, reason string) (isNew bool) {
	isNew = d.park(m)

	d.mu.Lock()
	if d.report.HeldBySource == nil {
		d.report.HeldBySource = make(map[string]string)
	}
	_, told := d.report.HeldBySource[m.Job.Source]
	if !told {
		d.report.HeldBySource[m.Job.Source] = reason
	}
	d.mu.Unlock()

	if !told {
		fmt.Fprintf(d.stderr, "crawlctl: leaving %s jobs in the queue: %s\n", m.Job.Source, reason)
	}
	return isNew
}

// releaseHeld makes every held message immediately visible again, so a job this
// run declined is available to the next one straight away instead of waiting
// out a visibility timeout.
func (d *drainer) releaseHeld() {
	d.mu.Lock()
	msgs := make([]core.Message, 0, len(d.held))
	for _, m := range d.held {
		msgs = append(msgs, m)
	}
	d.held = make(map[string]core.Message)
	d.mu.Unlock()

	for _, m := range msgs {
		// A lease that has already lapsed is not an error: the job is visible
		// again, which is exactly what this call is trying to achieve.
		if err := d.opts.Queue.Extend(d.releaseCtx, m, 0); err != nil &&
			!errors.Is(err, queuelocal.ErrUnknownHandle) {
			d.log.Warn("crawlctl: releasing a held job failed", "job", m.Job.ID, "error", err)
		}
	}
}

// handle executes one job and acknowledges it.
func (d *drainer) handle(m core.Message) {
	defer d.endJob()

	crawler, ok := d.opts.Registry.Get(m.Job.Source)
	if !ok {
		// eligible() already checked this; reaching here means the registry
		// changed underneath us, which nothing does.
		d.fail(m.Job, fmt.Errorf("no crawler registered under %q", m.Job.Source))
		return
	}

	log := d.log.With("source", m.Job.Source, "kind", string(m.Job.Kind), "job", m.Job.ID)
	log.Debug("crawlctl: job started", "attempt", m.Job.Attempt)

	result, err := crawler.Handle(d.jobCtx, m.Job, d.opts.Deps)
	if err != nil {
		// The message is deliberately NOT deleted. Its lease expires, the
		// queue redelivers it, and it dead-letters after the configured number
		// of attempts — the same at-least-once behaviour SQS gives the Lambda
		// worker.
		d.fail(m.Job, err)
		log.Error("crawlctl: job failed", "error", err)
		return
	}

	if len(result.NextJobs) > 0 {
		// Follow-on work is enqueued before the parent is acknowledged. The
		// other order can lose a fan-out entirely: acknowledge first, crash,
		// and the discovery that produced a hundred fetch jobs is gone.
		if err := d.opts.Queue.Enqueue(d.jobCtx, result.NextJobs); err != nil {
			d.fail(m.Job, fmt.Errorf("enqueue %d follow-on job(s): %w", len(result.NextJobs), err))
			log.Error("crawlctl: enqueueing follow-on jobs failed", "error", err)
			return
		}
	}

	if err := d.opts.Queue.Delete(d.jobCtx, m); err != nil {
		if errors.Is(err, queuelocal.ErrUnknownHandle) {
			// Another worker owns this job now, so this result may be a
			// duplicate. The record layer upserts on a deterministic RecordID,
			// so it is safe — but it must be visible.
			log.Warn("crawlctl: lease lost before acknowledgement; this job will be redelivered",
				"error", err)
		} else {
			d.fail(m.Job, fmt.Errorf("acknowledge: %w", err))
			return
		}
	}

	d.succeed(result, len(result.NextJobs))
	log.Info("crawlctl: job done",
		"records", result.RecordCount,
		"artifacts", len(result.ArtifactKeys),
		"next_jobs", len(result.NextJobs),
		"not_modified", result.NotModified,
		"notes", result.Notes)
}

// beginJob accounts for a dispatch.
func (d *drainer) beginJob() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inflight++
	d.report.Dispatched++
}

// endJob accounts for a completed dispatch.
func (d *drainer) endJob() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inflight--
}

// succeed records a successful job.
func (d *drainer) succeed(r core.Result, enqueued int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.report.Succeeded++
	d.report.Records += r.RecordCount
	d.report.Enqueued += enqueued
	if r.NotModified {
		d.report.NotModified++
	}
}

// fail records a failed job.
func (d *drainer) fail(job core.Job, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.report.Failed++
	d.report.Failures = append(d.report.Failures, jobFailure{
		Source: job.Source, Kind: string(job.Kind), JobID: job.ID, Error: err.Error(),
	})
}

func (d *drainer) dispatched() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.report.Dispatched
}

func (d *drainer) inflightCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.inflight
}

// limitReached reports whether --max-jobs has been hit, and records it.
func (d *drainer) limitReached() bool {
	if d.opts.MaxJobs <= 0 {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.report.Dispatched >= d.opts.MaxJobs {
		d.report.LimitReached = true
		return true
	}
	return false
}

// discardLogger is the no-op core.Logger used when drain is given none.
type discardLogger struct{}

func (discardLogger) Debug(string, ...any)      {}
func (discardLogger) Info(string, ...any)       {}
func (discardLogger) Warn(string, ...any)       {}
func (discardLogger) Error(string, ...any)      {}
func (d discardLogger) With(...any) core.Logger { return d }
