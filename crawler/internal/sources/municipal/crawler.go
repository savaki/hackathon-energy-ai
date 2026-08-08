package municipal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// Source is the [core.Envelope] Source value for every record this package
// emits.
const Source = "municipal"

// SocrataName is the registry key for the Socrata permit crawler.
const SocrataName = "municipal.socrata"

// DatasetPermitsCommercial is the dataset name for emitted permits. Every
// catalog city writes here — the payload carries the city — so a consumer has
// one table to watch, not one per municipality.
const DatasetPermitsCommercial = "permits_commercial"

// DefaultPageLimit is the SoQL $limit per page. 1000 is the ceiling a
// tokenless client gets on this API version; asking for less would only
// multiply requests against a host whose robots.txt requests a crawl delay.
const DefaultPageLimit = 1000

// MaxPageLimit bounds a configured page size to the verified tokenless
// ceiling.
const MaxPageLimit = 1000

// MaxPages bounds one sweep's pagination chain. 500 pages at the default
// limit is half a million rows — far beyond any incremental sweep, so hitting
// it means the cursor is not advancing and the chain must stop rather than
// crawl the dataset forever.
const MaxPages = 500

// DefaultBackfillStart is where a first run with no checkpoint begins.
// Austin's dataset reaches back decades; two-plus years of history is enough
// to seed joins against the state-level sources without hammering the portal.
const DefaultBackfillStart = "2024-01-01T00:00:00.000"

// EnvAppToken names the environment variable an optional Socrata application
// token is read from when [Config.AppToken] is empty. A token only raises
// throttling limits; public datasets require none, and this crawler never
// fails for lack of one.
const EnvAppToken = "SOCRATA_APP_TOKEN"

// Job parameter keys.
const (
	// ParamDataset is the catalog key ("{host}/{4x4}") a job operates on.
	ParamDataset = "dataset"
	// ParamSince is the inclusive applieddate lower bound, as a SoQL
	// floating-timestamp literal. Fixed for a whole sweep.
	ParamSince = "since"
	// ParamOffset is the SoQL $offset of the page to fetch.
	ParamOffset = "offset"
	// ParamLimit is the SoQL $limit used for the sweep.
	ParamLimit = "limit"
	// ParamArtifactKey is the object-store key of stored raw bytes.
	ParamArtifactKey = "artifact_key"
	// ParamSourceURL is the URL an artifact was fetched from.
	ParamSourceURL = "source_url"
	// ParamFetchedAt is the RFC3339 fetch time.
	ParamFetchedAt = "fetched_at"
	// ParamForce disables the already-stored short circuit when "true".
	ParamForce = "force"
)

// Metadata keys written alongside raw artifacts.
const (
	MetaSourceURL = "source_url"
	MetaFetchedAt = "fetched_at"
	MetaDataset   = "dataset"
	MetaOffset    = "offset"
	MetaSince     = "since"
)

// Config configures a [Crawler]. The zero value is the verified production
// configuration.
type Config struct {
	// Datasets restricts the crawl to these catalog keys ("{host}/{4x4}").
	// Empty means every entry in [Catalog].
	Datasets []string
	// PageLimit overrides [DefaultPageLimit], clamped to [MaxPageLimit].
	PageLimit int
	// BackfillStart overrides [DefaultBackfillStart] for datasets with no
	// checkpoint yet. Zero means the default.
	BackfillStart time.Time
	// AppToken is an optional Socrata application token, sent as X-App-Token.
	// Empty falls back to [EnvAppToken]; absent entirely is fine.
	AppToken string
	// SchemaVersion is stamped on every emitted envelope. Zero means 1.
	SchemaVersion int
}

// Crawler implements [core.Crawler] for municipal Socrata permit datasets.
// It is stateless and safe for concurrent use.
type Crawler struct {
	entries       []DatasetEntry
	pageLimit     int
	backfillStart string
	appToken      string
	schemaVersion int
}

var _ core.Crawler = (*Crawler)(nil)

// New returns a crawler configured by cfg, falling back to the documented
// defaults for absent values. Catalog keys in cfg.Datasets that match nothing
// are dropped here and reported at discovery, matching the txcomptroller
// constructor's tolerance.
func New(cfg Config) *Crawler {
	c := &Crawler{
		pageLimit:     cfg.PageLimit,
		backfillStart: DefaultBackfillStart,
		appToken:      strings.TrimSpace(cfg.AppToken),
		schemaVersion: cfg.SchemaVersion,
	}
	if c.pageLimit <= 0 {
		c.pageLimit = DefaultPageLimit
	}
	if c.pageLimit > MaxPageLimit {
		c.pageLimit = MaxPageLimit
	}
	if !cfg.BackfillStart.IsZero() {
		c.backfillStart = cfg.BackfillStart.Format(soqlTimeLayout)
	}
	if c.appToken == "" {
		c.appToken = strings.TrimSpace(os.Getenv(EnvAppToken))
	}
	if c.schemaVersion <= 0 {
		c.schemaVersion = 1
	}
	if len(cfg.Datasets) == 0 {
		c.entries = slices.Clone(Catalog)
	} else {
		for _, key := range cfg.Datasets {
			if e, ok := LookupDataset(key); ok {
				c.entries = append(c.entries, e)
			}
		}
	}
	return c
}

// Name returns the registry key, [SocrataName].
func (c *Crawler) Name() string { return SocrataName }

// Seeds returns the single discovery job that starts an incremental sweep of
// every configured dataset.
func (c *Crawler) Seeds() []core.Job {
	return []core.Job{c.job(core.KindDiscover, nil, 5)}
}

// Handle executes one job.
//
//	discover → one fetch job per dataset, windowed from its checkpoint
//	fetch    → GET one SoQL page, store it verbatim, enqueue its parse job
//	           and, on a full page, the fetch job for the next page
//	parse    → decode a stored page into records and advance the cursor
//
// Pagination fans out through the queue rather than looping in-process, for
// the same reason tceq.permitsearch does: a worker that dies on page 7 loses
// one page, not the sweep, and every page is an independently replayable
// artifact.
func (c *Crawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(ctx, job, deps)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("municipal: unsupported job kind %q", job.Kind)
	}
}

// discover fans out one first-page fetch job per configured dataset, each
// windowed from that dataset's checkpoint (or the backfill start on a first
// run). The since literal is fixed here for the whole sweep so that every
// page of the chain queries one consistent window.
func (c *Crawler) discover(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	only := strings.TrimSpace(job.Params[ParamDataset])
	state, err := c.loadState(ctx, deps)
	if err != nil {
		return core.Result{}, err
	}

	jobs := make([]core.Job, 0, len(c.entries))
	for _, e := range c.entries {
		if only != "" && e.Key() != only {
			continue
		}
		since := c.backfillStart
		if cp := state.Get(e.Key()); cp.LastApplied != "" {
			since = cp.LastApplied
		}
		params := map[string]string{
			ParamDataset: e.Key(),
			ParamSince:   since,
			ParamOffset:  "0",
			ParamLimit:   itoa(c.pageLimit),
		}
		if job.Params[ParamForce] == "true" {
			params[ParamForce] = "true"
		}
		jobs = append(jobs, c.job(core.KindFetch, params, job.Priority))
	}
	if len(jobs) == 0 {
		return core.Result{}, fmt.Errorf("municipal: no datasets selected (filter %q of %d configured)",
			only, len(c.entries))
	}
	return core.Result{
		NextJobs: jobs,
		Notes:    fmt.Sprintf("enqueued %d dataset sweeps", len(jobs)),
	}, nil
}

// QueryURL builds the SoQL page URL for one window of one dataset.
//
// The where clause is the entry's commercial filter ANDed with an inclusive
// applieddate lower bound, and ordering is ascending (applieddate, permit
// number) so that paging is deterministic and the final page carries the
// sweep's maximum applieddate. url.Values encoding sorts parameter names, so
// equal inputs always produce byte-identical URLs — which is what makes the
// artifact provenance and the test fakes exact.
func QueryURL(e DatasetEntry, since string, limit, offset int) string {
	where := fmt.Sprintf("%s AND %s >= '%s'", e.CommercialFilter, e.Fields.AppliedDate, since)
	order := e.Fields.AppliedDate + "," + e.Fields.PermitNumber
	q := url.Values{
		"$limit":  {itoa(limit)},
		"$offset": {itoa(offset)},
		"$order":  {order},
		"$where":  {where},
	}
	return e.ResourceURL() + "?" + q.Encode()
}

// fetch retrieves one page, stores it verbatim, and enqueues its parse job
// plus — when the page came back full — the next page's fetch job.
func (c *Crawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	if deps.HTTP == nil {
		return core.Result{}, fmt.Errorf("municipal: nil HTTP client")
	}
	entry, err := c.entry(job)
	if err != nil {
		return core.Result{}, err
	}
	since, err := sinceParam(job)
	if err != nil {
		return core.Result{}, err
	}
	offset, err := intParam(job, ParamOffset, 0)
	if err != nil {
		return core.Result{}, err
	}
	limit, err := intParam(job, ParamLimit, c.pageLimit)
	if err != nil {
		return core.Result{}, err
	}
	limit = min(max(limit, 1), MaxPageLimit)
	if offset >= MaxPages*limit {
		return core.Result{}, fmt.Errorf("municipal: %s: pagination reached %d pages of %d without draining; "+
			"refusing to continue", entry.Key(), MaxPages, limit)
	}

	u := QueryURL(entry, since, limit, offset)
	headers := map[string]string{"Accept": "application/json"}
	if c.appToken != "" {
		headers["X-App-Token"] = c.appToken
	}
	resp, err := deps.HTTP.Do(ctx, core.Request{URL: u, Headers: headers})
	if err != nil {
		return core.Result{}, fmt.Errorf("municipal: %s offset %d: %w", entry.Key(), offset, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return core.Result{}, fmt.Errorf("municipal: %s offset %d: status %d", entry.Key(), offset, resp.StatusCode)
	}

	// Count rows before storing: a Socrata error document is a JSON object,
	// not an array, and storing one under a page key would fail a parse job
	// days later instead of this fetch now.
	var rows []json.RawMessage
	if err := json.Unmarshal(resp.Body, &rows); err != nil {
		return core.Result{}, fmt.Errorf("municipal: %s offset %d: response is not a row array: %w",
			entry.Key(), offset, err)
	}

	if len(rows) == 0 {
		return core.Result{
			NotModified: true,
			Notes:       fmt.Sprintf("%s: empty page at offset %d — window drained", entry.Key(), offset),
		}, nil
	}

	fetchedAt := resp.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = now(deps)
	}
	key := artifactKey(entry, fetchedAt, resp.Body, offset)
	meta := map[string]string{
		MetaSourceURL: finalURL(resp, u),
		MetaFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
		MetaDataset:   entry.Key(),
		MetaOffset:    itoa(offset),
		MetaSince:     since,
	}
	existed, err := storeArtifact(ctx, deps.Store, key, resp.Body, meta, job.Params[ParamForce] == "true")
	if err != nil {
		return core.Result{}, err
	}

	next := []core.Job{c.job(core.KindParse, map[string]string{
		ParamDataset:     entry.Key(),
		ParamArtifactKey: key,
		ParamSourceURL:   meta[MetaSourceURL],
		ParamFetchedAt:   meta[MetaFetchedAt],
	}, job.Priority)}

	// A full page means the window may hold more; a short page is the end of
	// the sweep. Exact-limit false positives cost one extra request that
	// returns the empty page handled above.
	if len(rows) == limit {
		next = append(next, c.job(core.KindFetch, map[string]string{
			ParamDataset: entry.Key(),
			ParamSince:   since,
			ParamOffset:  itoa(offset + limit),
			ParamLimit:   itoa(limit),
		}, job.Priority))
	}

	return core.Result{
		ArtifactKeys: []string{key},
		NotModified:  existed,
		NextJobs:     next,
		Notes: fmt.Sprintf("%s: %d rows at offset %d (limit %d)",
			entry.Key(), len(rows), offset, limit),
	}, nil
}

// parse decodes a stored page into records and advances the dataset's cursor.
func (c *Crawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	entry, err := c.entry(job)
	if err != nil {
		return core.Result{}, err
	}
	key := strings.TrimSpace(job.Params[ParamArtifactKey])
	if key == "" {
		return core.Result{}, fmt.Errorf("municipal: parse job has no %s param", ParamArtifactKey)
	}
	body, meta, err := loadArtifact(ctx, deps.Store, key)
	if err != nil {
		return core.Result{}, err
	}
	sourceURL, fetchedAt, err := provenance(job, meta)
	if err != nil {
		return core.Result{}, err
	}

	page, err := DecodePage(body, entry)
	if err != nil {
		return core.Result{}, err
	}
	log := logger(deps)
	if page.SkippedNoKey > 0 {
		log.Warn("municipal: rows without a permit number skipped",
			"dataset", entry.Key(), "artifact", key, "skipped", page.SkippedNoKey)
	}
	if page.Duplicates > 0 {
		log.Warn("municipal: duplicate permit numbers in one page",
			"dataset", entry.Key(), "artifact", key, "duplicates", page.Duplicates)
	}

	b := records.Builder{
		Source:        Source,
		Dataset:       DatasetPermitsCommercial,
		SourceURL:     sourceURL,
		ArtifactKey:   key,
		FetchedAt:     fetchedAt,
		SchemaVersion: c.schemaVersion,
	}
	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source:    Source,
		Dataset:   DatasetPermitsCommercial,
		Partition: fetchedAt,
		// One parse job per page, every page in one partition: exactly the
		// collision DiscriminatorFromKey exists for.
		Discriminator: records.DiscriminatorFromKey(key),
		Meta:          map[string]string{MetaDataset: entry.Key(), MetaSourceURL: sourceURL},
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("municipal: creating batch writer: %w", err)
	}
	defer w.Close(ctx) //nolint:errcheck // idempotent; the success path checks the error

	var tagged int
	for _, p := range page.Permits {
		if p.Energy.Relevant() {
			tagged++
		}
		env, err := b.Envelope(p.NaturalKey(), p.ObservedAt, p)
		if err != nil {
			return core.Result{}, fmt.Errorf("municipal: permit %s: %w", p.PermitNumber, err)
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, fmt.Errorf("municipal: permit %s: %w", p.PermitNumber, err)
		}
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("municipal: finalising records: %w", err)
	}

	// Advance the cursor monotonically. Pages complete through the queue in
	// no guaranteed order, but Advance never moves backwards, so the cursor
	// converges on the sweep's maximum regardless of completion order — and a
	// sweep that dies mid-chain resumes from what it actually ingested.
	if deps.State != nil {
		state, err := c.loadState(ctx, deps)
		if err != nil {
			return core.Result{}, err
		}
		cp := state.Get(entry.Key()).Advance(page.MaxApplied, len(page.Permits), now(deps))
		state.Set(cp)
		encoded, err := state.Encode()
		if err != nil {
			return core.Result{}, err
		}
		if err := deps.State.PutCheckpoint(ctx, SocrataName, encoded); err != nil {
			return core.Result{}, fmt.Errorf("municipal: saving checkpoint: %w", err)
		}
	}

	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		Notes: fmt.Sprintf("%s: %d permits (%d energy-tagged), cursor candidate %s",
			entry.Key(), len(page.Permits), tagged, page.MaxApplied),
	}, nil
}

// loadState reads the persisted cursor set. A missing state store is not an
// error: a one-shot replay has no cursor to keep.
func (c *Crawler) loadState(ctx context.Context, deps core.Deps) (*CheckpointState, error) {
	if deps.State == nil {
		return &CheckpointState{Version: 1, Datasets: map[string]Checkpoint{}}, nil
	}
	raw, err := deps.State.GetCheckpoint(ctx, SocrataName)
	if err != nil {
		return nil, fmt.Errorf("municipal: loading checkpoint: %w", err)
	}
	return LoadCheckpointState(raw)
}

// entry resolves the dataset named in a job against the configured catalog.
func (c *Crawler) entry(job core.Job) (DatasetEntry, error) {
	key := strings.TrimSpace(job.Params[ParamDataset])
	if key == "" {
		return DatasetEntry{}, fmt.Errorf("municipal: job has no %s param", ParamDataset)
	}
	for _, e := range c.entries {
		if e.Key() == key {
			return e, nil
		}
	}
	return DatasetEntry{}, fmt.Errorf("municipal: unknown dataset %q", key)
}

// sinceParam validates the sweep window's lower bound. The literal is
// interpolated into a SoQL string, so anything that does not parse as the
// exact floating-timestamp layout is rejected — a job cannot smuggle a quote
// into the query.
func sinceParam(job core.Job) (string, error) {
	v := strings.TrimSpace(job.Params[ParamSince])
	if v == "" {
		return "", fmt.Errorf("municipal: job has no %s param", ParamSince)
	}
	if _, err := time.Parse(soqlTimeLayout, v); err != nil {
		return "", fmt.Errorf("municipal: bad %s param %q: want layout %s", ParamSince, v, soqlTimeLayout)
	}
	return v, nil
}

// intParam reads a non-negative integer parameter, defaulting when absent.
func intParam(job core.Job, name string, def int) (int, error) {
	v := strings.TrimSpace(job.Params[name])
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("municipal: bad %s param %q", name, v)
	}
	return n, nil
}

// job builds a deterministic job for this source. Equal params in any map
// iteration order produce the same ID, so re-enqueueing identical work is
// detectable.
func (c *Crawler) job(kind core.JobKind, params map[string]string, priority int) core.Job {
	parts := make([]string, 0, len(params)*2)
	for _, k := range slices.Sorted(maps.Keys(params)) {
		parts = append(parts, k, params[k])
	}
	return core.Job{
		ID:       records.RecordID(Source, string(kind), parts...),
		Source:   SocrataName,
		Kind:     kind,
		Params:   params,
		Priority: priority,
	}
}

// artifactKey builds a content-addressed object key in the layout
// docs/ARCHITECTURE.md fixes for every source:
//
//	raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/{sha256[:12]}-{filename}
//
// Hashing the body rather than the URL is what makes a re-fetch of unchanged
// bytes a no-op instead of a duplicate.
func artifactKey(e DatasetEntry, at time.Time, body []byte, offset int) string {
	sum := sha256.Sum256(body)
	name := fmt.Sprintf("%s-%s-o%07d.json", strings.ToLower(e.City), e.DatasetID, offset)
	return fmt.Sprintf("raw/%s/%s/%s/%s-%s",
		Source, DatasetPermitsCommercial, at.UTC().Format("2006/01/02"),
		hex.EncodeToString(sum[:])[:12], name)
}

// storeArtifact writes fetched bytes verbatim with the provenance metadata a
// later parse job needs, reporting whether identical bytes were already
// stored so a caller can report a no-op honestly.
func storeArtifact(ctx context.Context, store core.ObjectStore, key string, body []byte,
	meta map[string]string, force bool) (existed bool, err error) {
	if store == nil {
		return false, fmt.Errorf("municipal: nil object store")
	}
	if !force {
		existed, err = store.Exists(ctx, key)
		if err != nil {
			return false, fmt.Errorf("municipal: stat artifact %s: %w", key, err)
		}
		if existed {
			return true, nil
		}
	}
	if err := store.Put(ctx, key, bytes.NewReader(body), meta); err != nil {
		return false, fmt.Errorf("municipal: store artifact %s: %w", key, err)
	}
	return false, nil
}

// loadArtifact reads a stored artifact and the provenance metadata written
// with it. The metadata map is never nil on success.
func loadArtifact(ctx context.Context, store core.ObjectStore, key string) ([]byte, map[string]string, error) {
	if store == nil {
		return nil, nil, fmt.Errorf("municipal: nil object store")
	}
	rc, err := store.Get(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("municipal: read artifact %s: %w", key, err)
	}
	defer func() { _ = rc.Close() }()
	body, err := io.ReadAll(rc)
	if err != nil {
		return nil, nil, fmt.Errorf("municipal: read artifact %s: %w", key, err)
	}
	meta, err := store.Meta(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("municipal: read artifact metadata %s: %w", key, err)
	}
	if meta == nil {
		meta = map[string]string{}
	}
	return body, meta, nil
}

// provenance recovers the SourceURL and FetchedAt a parse job must stamp on
// every record. Job params win over stored metadata so a replay can override,
// and a missing fetch time is an error rather than a zero timestamp:
// records.Validate would reject the envelope anyway, and failing here names
// the artifact instead of the record.
func provenance(job core.Job, meta map[string]string) (sourceURL string, fetchedAt time.Time, err error) {
	pick := func(k string) string {
		if v := strings.TrimSpace(job.Params[k]); v != "" {
			return v
		}
		return strings.TrimSpace(meta[k])
	}
	sourceURL = pick(ParamSourceURL)
	if sourceURL == "" {
		return "", time.Time{}, fmt.Errorf("municipal: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaSourceURL)
	}
	raw := pick(ParamFetchedAt)
	if raw == "" {
		return "", time.Time{}, fmt.Errorf("municipal: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaFetchedAt)
	}
	fetchedAt, err = time.Parse(time.RFC3339, raw)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("municipal: artifact %q has unparseable %s %q: %w",
			job.Params[ParamArtifactKey], MetaFetchedAt, raw, err)
	}
	return sourceURL, fetchedAt.UTC(), nil
}

// finalURL prefers the redirected URL when the client reports one.
func finalURL(resp *core.Response, requested string) string {
	if resp.FinalURL != "" {
		return resp.FinalURL
	}
	return requested
}

// nopLogger absorbs log calls when core.Deps.Log is nil, so every call site
// can log unconditionally.
type nopLogger struct{}

func (nopLogger) Debug(string, ...any)      {}
func (nopLogger) Info(string, ...any)       {}
func (nopLogger) Warn(string, ...any)       {}
func (nopLogger) Error(string, ...any)      {}
func (n nopLogger) With(...any) core.Logger { return n }

func logger(deps core.Deps) core.Logger {
	if deps.Log == nil {
		return nopLogger{}
	}
	return deps.Log
}

// now returns the injected clock's time. Nothing in this package reads the
// wall clock directly: a test that cannot control time cannot assert on it.
func now(deps core.Deps) time.Time {
	if deps.Clock == nil {
		return time.Time{}
	}
	return deps.Clock.Now()
}
