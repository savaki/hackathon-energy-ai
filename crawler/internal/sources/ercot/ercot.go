package ercot

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// Config tunes the crawler. The zero value is usable but will refuse to fetch:
// see [Config.AllowRobotsDisallowed].
type Config struct {
	// Mode selects where editions come from. Empty means [IngestDrop], which
	// is the default and the only mode that needs no override.
	Mode IngestMode

	// DropDir is the local directory scanned for manually downloaded editions
	// in [IngestDrop] mode. Empty means [DefaultDropDir].
	//
	// In AWS the equivalent is an S3 prefix that an operator uploads into; the
	// job model is unchanged either way, because only the acquisition leg
	// differs.
	DropDir string

	// AllowRobotsDisallowed opts into the NETWORK ingest mode, whose endpoints
	// ERCOT's robots.txt disallows.
	//
	// This is not a convenience flag, and it is not the supported path.
	// https://www.ercot.com/robots.txt contains "User-agent: *" with
	// "Disallow: /misapp" and "Disallow: /misdownload", and those two paths are
	// the archive listing and the artifact download — the entire source.
	// Verified live on 2026-08-06; docs/SOURCES.md does not mention it.
	//
	// With this false — the default — any network leg fails with
	// [ErrRobotsRestricted] BEFORE a request is made, and the crawler runs from
	// the drop directory instead. Setting it true is deliberately greppable in
	// review, exactly as docs/ARCHITECTURE.md requires, and should only follow
	// written authorisation from ERCOT. See [SanctionedAutomationNote].
	AllowRobotsDisallowed bool

	// MaxEditions caps discovery to the newest N editions. Zero means every
	// edition, which is the default and the point of this source: the
	// month-over-month history is the product.
	MaxEditions int

	// SincePeriod restricts discovery to editions at or after this month.
	// Zero value means no restriction.
	SincePeriod Period

	// DisableDiff stops snapshot parse jobs from emitting diff jobs. Diffing is
	// the differentiating feature, so this exists only for isolating a parser
	// problem.
	DisableDiff bool

	// ListURL overrides the archive listing endpoint. Tests point it at an
	// httptest server; production leaves it empty.
	ListURL string

	// DownloadBase overrides the artifact download endpoint prefix, to which
	// the DocID is appended. Tests only.
	DownloadBase string
}

// Crawler implements core.Crawler for the ERCOT GIS report.
//
// It is stateless and safe for concurrent use: every piece of per-job state
// travels in core.Job.Params or the object store, because Lambda runs many
// copies of it.
type Crawler struct {
	cfg Config
}

// compile-time proof that the implementation satisfies the contract.
var _ core.Crawler = (*Crawler)(nil)

// New returns a Crawler.
//
// It returns an error only for a configuration that could never work, so a
// caller can fail at wiring time rather than on the first job.
//
// This package deliberately does not register itself in an init function.
// Registration is the caller's decision because [Config.AllowRobotsDisallowed]
// must be set consciously:
//
//	c, err := ercot.New(ercot.Config{AllowRobotsDisallowed: true})
//	if err != nil { return err }
//	registry.Default().Register(c)
func New(cfg Config) (*Crawler, error) {
	if cfg.MaxEditions < 0 {
		return nil, fmt.Errorf("ercot: MaxEditions must not be negative, got %d", cfg.MaxEditions)
	}
	if cfg.ListURL == "" {
		cfg.ListURL = ListURL
	}
	if cfg.DownloadBase == "" {
		cfg.DownloadBase = downloadBase
	}
	if cfg.DropDir == "" {
		cfg.DropDir = DefaultDropDir
	}
	if cfg.Mode == "" {
		cfg.Mode = IngestDrop
	}
	if cfg.Mode != IngestDrop && cfg.Mode != IngestNetwork {
		return nil, fmt.Errorf("ercot: unknown ingest mode %q (want %q or %q)", cfg.Mode, IngestDrop, IngestNetwork)
	}
	if cfg.Mode == IngestNetwork && !cfg.AllowRobotsDisallowed {
		return nil, fmt.Errorf("ercot: ingest mode %q requires Config.AllowRobotsDisallowed: %w", IngestNetwork, ErrRobotsRestricted)
	}
	return &Crawler{cfg: cfg}, nil
}

// Name returns the registry key, "ercot.gis".
func (c *Crawler) Name() string { return Source }

// Seeds returns the jobs that start a full crawl: a single discovery of the
// archive, which fans out into one fetch job per edition.
func (c *Crawler) Seeds() []core.Job {
	return []core.Job{newJob(core.KindDiscover, 100, map[string]string{})}
}

// ErrUnknownJobKind is returned for a job kind this crawler does not implement.
var ErrUnknownJobKind = errors.New("ercot: unknown job kind")

// Handle executes one job, dispatching on job.Kind.
//
// Handle is idempotent. A repeated fetch of an already-stored artifact is a
// no-op reported as core.Result.NotModified; a repeated parse re-emits records
// with identical RecordIDs and byte-identical batch objects, so the storage
// layer upserts rather than duplicating.
func (c *Crawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	// The job kind is validated before the dependencies so that an unroutable
	// job reports the thing that is actually wrong with it.
	switch job.Kind {
	case core.KindDiscover, core.KindFetch, core.KindParse:
	default:
		return core.Result{}, fmt.Errorf("%w: %q", ErrUnknownJobKind, job.Kind)
	}
	if err := validateDeps(job.Kind, deps); err != nil {
		return core.Result{}, err
	}
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(ctx, job, deps)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	default: // core.KindParse
		switch mode := job.Params[ParamMode]; mode {
		case "", ModeSnapshot:
			return c.parseSnapshot(ctx, job, deps)
		case ModeDiff:
			return c.parseDiff(ctx, job, deps)
		default:
			return core.Result{}, fmt.Errorf("ercot: unknown parse %s=%q (want %q or %q)",
				ParamMode, mode, ModeSnapshot, ModeDiff)
		}
	}
}

// validateDeps checks the injected environment up front so a missing
// dependency is a clear error naming the field, not a nil dereference deep in a
// parse loop.
func validateDeps(kind core.JobKind, deps core.Deps) error {
	var missing []string
	if deps.Store == nil {
		missing = append(missing, "Store")
	}
	// A parse job runs entirely against stored bytes, and drop ingest reads
	// from disk, so an HTTP client is only required for the network mode. It is
	// checked at the point of use rather than here.
	_ = kind
	// A nil Queue is fine everywhere: fan-out is reported through
	// Result.NextJobs and the runtime does the enqueueing.
	if len(missing) > 0 {
		return fmt.Errorf("ercot: core.Deps is missing %s", strings.Join(missing, ", "))
	}
	return nil
}

// log returns a logger, falling back to a no-op so every call site can log
// unconditionally without a nil check.
func log(deps core.Deps) core.Logger {
	if deps.Log == nil {
		return nopLogger{}
	}
	return deps.Log
}

// nopLogger discards everything. Used when core.Deps.Log is nil.
type nopLogger struct{}

// Debug discards the message.
func (nopLogger) Debug(string, ...any) {}

// Info discards the message.
func (nopLogger) Info(string, ...any) {}

// Warn discards the message.
func (nopLogger) Warn(string, ...any) {}

// Error discards the message.
func (nopLogger) Error(string, ...any) {}

// With returns the same discarding logger.
func (n nopLogger) With(...any) core.Logger { return n }

// now returns the current time from the injected clock, falling back to the
// wall clock only when no clock was injected.
func now(deps core.Deps) time.Time {
	if deps.Clock == nil {
		return time.Now().UTC()
	}
	return deps.Clock.Now()
}

// paramBool reads a boolean job parameter. Anything unparseable is false: a
// typo in a hand-written job must not silently enable a destructive option
// like force.
func paramBool(job core.Job, name string) bool {
	v, ok := job.Params[name]
	if !ok {
		return false
	}
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	return err == nil && b
}

// paramInt reads an integer job parameter, returning def when absent or
// unparseable.
func paramInt(job core.Job, name string, def int) int {
	v, ok := job.Params[name]
	if !ok {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

// paramTime reads an RFC3339 job parameter, preserving its offset.
func paramTime(job core.Job, name string) (time.Time, error) {
	v := strings.TrimSpace(job.Params[name])
	if v == "" {
		return time.Time{}, fmt.Errorf("ercot: job %s is missing required param %q", job.Kind, name)
	}
	t, err := time.Parse(timeLayout, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("ercot: job param %q=%q: %w", name, v, err)
	}
	return t, nil
}

// paramRequired reads a job parameter that must be present and non-empty.
func paramRequired(job core.Job, name string) (string, error) {
	v := strings.TrimSpace(job.Params[name])
	if v == "" {
		return "", fmt.Errorf("ercot: job %s is missing required param %q", job.Kind, name)
	}
	return v, nil
}
