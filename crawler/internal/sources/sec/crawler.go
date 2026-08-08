package sec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// Job parameter keys.
const (
	// ParamQuery names the catalog query a job runs, or filters discovery to
	// one query. For ad-hoc jobs it carries the [AdHocQuery] name.
	ParamQuery = "query"
	// ParamPhrase carries an ad-hoc exact phrase — typically a project or LLC
	// name from the entity-resolution layer. Setting it on a discover job
	// bypasses the catalog.
	ParamPhrase = "phrase"
	// ParamForms is a comma-separated root-form list, e.g. "8-K,10-K".
	ParamForms = "forms"
	// ParamSince and ParamUntil bound file_date, "YYYY-MM-DD", inclusive.
	ParamSince = "since"
	ParamUntil = "until"
	// ParamTarget selects what a fetch job retrieves: [TargetSearch] or
	// [TargetDocument]. Empty means search.
	ParamTarget = "target"
	// ParamURL is the absolute URL fetched.
	ParamURL = "url"
	// ParamHitID carries the hit identity on a document fetch, for provenance.
	ParamHitID = "hit"
	// ParamArtifact is the object-store key of the stored raw bytes.
	ParamArtifact = "artifact"
	// ParamFetchedAt is the RFC3339 fetch time.
	ParamFetchedAt = "fetched_at"
	// ParamForce disables the not-modified short circuit when "true".
	ParamForce = "force"
	// ParamFetchDocuments, when "true", makes the parse of a search capture
	// enqueue document fetches for its hits, bounded by
	// [Config.MaxDocumentJobs]. Off by default: hit metadata alone answers
	// "which filings mention this", and fan-out to full documents is a cost
	// the caller must opt into.
	ParamFetchDocuments = "fetch_documents"
)

// Fetch targets.
const (
	TargetSearch   = "search"
	TargetDocument = "document"
)

// Defaults for [Config].
const (
	// DefaultLookbackDays is the first-run window when a query has no
	// checkpoint: long enough to seed a useful history, short enough that no
	// catalog query approaches the 10,000-result window.
	DefaultLookbackDays = 90
	// DefaultOverlapDays is re-crawled behind the checkpoint on every
	// incremental run, absorbing same-day indexing latency and any filing
	// indexed after our last pass over its file_date.
	DefaultOverlapDays = 3
	// DefaultMaxDocumentJobs bounds the document fetches one parse may
	// enqueue. Deliberately small: this is an opt-in enrichment, not a mirror
	// of EDGAR.
	DefaultMaxDocumentJobs = 25
)

// Config configures a [Crawler]. The zero value is the verified production
// configuration.
type Config struct {
	// FTSBase overrides [DefaultFTSBase].
	FTSBase string
	// ArchiveBase overrides [DefaultArchiveBase].
	ArchiveBase string
	// Queries replaces the default catalog. Empty means [DefaultQueries].
	Queries []QuerySpec
	// LookbackDays overrides [DefaultLookbackDays].
	LookbackDays int
	// OverlapDays overrides [DefaultOverlapDays].
	OverlapDays int
	// MaxPages bounds one search pull. Zero means the most the server can
	// serve: [MaxResultWindow]/[PageSize] pages.
	MaxPages int
	// MaxDocumentJobs overrides [DefaultMaxDocumentJobs].
	MaxDocumentJobs int
}

// Crawler implements core.Crawler for EDGAR full-text search. It is stateless
// and safe for concurrent use.
type Crawler struct {
	ftsBase     string
	archiveBase string
	queries     []QuerySpec
	lookback    int
	overlap     int
	maxPages    int
	maxDocJobs  int
}

var _ core.Crawler = (*Crawler)(nil)

// New returns a crawler configured by cfg, falling back to the documented
// defaults for absent values.
func New(cfg Config) *Crawler {
	c := &Crawler{
		ftsBase:     strings.TrimSpace(cfg.FTSBase),
		archiveBase: strings.TrimSpace(cfg.ArchiveBase),
		queries:     slices.Clone(cfg.Queries),
		lookback:    cfg.LookbackDays,
		overlap:     cfg.OverlapDays,
		maxPages:    cfg.MaxPages,
		maxDocJobs:  cfg.MaxDocumentJobs,
	}
	if c.ftsBase == "" {
		c.ftsBase = DefaultFTSBase
	}
	if c.archiveBase == "" {
		c.archiveBase = DefaultArchiveBase
	}
	if len(c.queries) == 0 {
		c.queries = DefaultQueries()
	}
	if c.lookback <= 0 {
		c.lookback = DefaultLookbackDays
	}
	if c.overlap <= 0 {
		c.overlap = DefaultOverlapDays
	}
	if c.maxPages <= 0 {
		c.maxPages = MaxResultWindow / PageSize
	}
	if c.maxDocJobs <= 0 {
		c.maxDocJobs = DefaultMaxDocumentJobs
	}
	return c
}

// Name returns the registry key, "sec.fts".
func (c *Crawler) Name() string { return Source }

// Seeds returns the single discovery job that starts an incremental crawl of
// the whole catalog.
func (c *Crawler) Seeds() []core.Job {
	return []core.Job{c.job(core.KindDiscover, nil, 0)}
}

// Handle executes one job.
func (c *Crawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(ctx, job, deps)
	case core.KindFetch:
		if job.Params[ParamTarget] == TargetDocument {
			return c.fetchDocument(ctx, job, deps)
		}
		return c.fetchSearch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("sec: unsupported job kind %q", job.Kind)
	}
}

// discover fans out one search fetch per query, windowed from each query's
// checkpoint. With [ParamPhrase] set it instead builds a single ad-hoc
// per-project query, which is the entity-resolution entry point.
func (c *Crawler) discover(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	now := deps.Clock.Now().UTC()

	if phrase := strings.TrimSpace(job.Params[ParamPhrase]); phrase != "" {
		spec := AdHocQuery(phrase, splitForms(job.Params[ParamForms]))
		since, until, err := c.windowFromParams(job, now)
		if err != nil {
			return core.Result{}, err
		}
		return core.Result{
			NextJobs: []core.Job{c.searchJob(spec, since, until, job)},
			Notes:    fmt.Sprintf("ad-hoc query %s", spec.Name),
		}, nil
	}

	state, err := c.loadState(ctx, deps)
	if err != nil {
		return core.Result{}, err
	}
	only := job.Params[ParamQuery]
	var jobs []core.Job
	for _, spec := range c.queries {
		if only != "" && spec.Name != only {
			continue
		}
		since, until, err := c.windowFromParams(job, now)
		if err != nil {
			return core.Result{}, err
		}
		if job.Params[ParamSince] == "" {
			// No explicit window: start where this query's checkpoint left
			// off, rewound by the overlap.
			if cp := state.Get(spec.Name); !cp.LastFileDate.IsZero() {
				since = cp.LastFileDate.AddDate(0, 0, -c.overlap)
			}
		}
		jobs = append(jobs, c.searchJob(spec, since, until, job))
	}
	if len(jobs) == 0 {
		return core.Result{}, fmt.Errorf("sec: no catalog query matches filter %q", only)
	}
	return core.Result{
		NextJobs: jobs,
		Notes:    fmt.Sprintf("enqueued %d query fetches", len(jobs)),
	}, nil
}

// searchJob builds the fetch job for one query over one window. Every fact the
// fetch and parse need travels in params, so an ad-hoc job replays exactly
// like a catalog one.
func (c *Crawler) searchJob(spec QuerySpec, since, until time.Time, parent core.Job) core.Job {
	params := map[string]string{
		ParamTarget: TargetSearch,
		ParamQuery:  spec.Name,
		ParamPhrase: spec.Phrase,
		ParamForms:  strings.Join(spec.Forms, ","),
		ParamSince:  since.Format("2006-01-02"),
		ParamUntil:  until.Format("2006-01-02"),
	}
	for _, k := range []string{ParamForce, ParamFetchDocuments} {
		if parent.Params[k] == "true" {
			params[k] = "true"
		}
	}
	return c.job(core.KindFetch, params, parent.Priority)
}

// fetchSearch runs one full-text search over one window, paging to completion,
// and stores the merged response verbatim.
func (c *Crawler) fetchSearch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	phrase := strings.TrimSpace(job.Params[ParamPhrase])
	if phrase == "" {
		return core.Result{}, fmt.Errorf("sec: search fetch has no %s param", ParamPhrase)
	}
	queryName := job.Params[ParamQuery]
	if queryName == "" {
		return core.Result{}, fmt.Errorf("sec: search fetch has no %s param", ParamQuery)
	}
	forms := splitForms(job.Params[ParamForms])
	now := deps.Clock.Now().UTC()
	since, until, err := c.windowFromParams(job, now)
	if err != nil {
		return core.Result{}, err
	}

	var (
		all      []Hit
		total    Total
		took     int
		firstURL string
		fetched  time.Time
	)
	for page := 0; ; page++ {
		if page >= c.maxPages {
			break
		}
		from := page * PageSize
		if from+PageSize > MaxResultWindow {
			// from=10000 answers an illegal_argument_exception; stop one page
			// short and report the truncation below.
			break
		}
		q := SearchQuery{Phrase: phrase, Forms: forms, Since: since, Until: until, From: from}
		u := q.URL(c.ftsBase)
		if firstURL == "" {
			firstURL = u
		}
		resp, err := deps.HTTP.Do(ctx, core.Request{URL: u})
		if err != nil {
			return core.Result{}, fmt.Errorf("sec: search page %d for %s: %w", page, queryName, err)
		}
		if resp.StatusCode == 403 {
			// Verified 2026-08-08: efts.sec.gov answers 403 to any request
			// without a User-Agent. The shared client sets one, so a 403 here
			// means the UA or rate policy needs attention, not a retry.
			return core.Result{}, fmt.Errorf("sec: search page %d for %s: status 403 "+
				"(EDGAR requires a declared User-Agent with contact info and <=10 req/s; "+
				"see https://www.sec.gov/os/accessing-edgar-data)", page, queryName)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return core.Result{}, fmt.Errorf("sec: search page %d for %s: status %d", page, queryName, resp.StatusCode)
		}
		decoded, err := DecodeResponse(resp.Body)
		if err != nil {
			return core.Result{}, fmt.Errorf("sec: search page %d for %s: %w", page, queryName, err)
		}
		total = decoded.Hits.Total
		took += decoded.Took
		fetched = resp.FetchedAt
		all = append(all, decoded.Hits.Hits...)
		if len(decoded.Hits.Hits) < PageSize {
			break
		}
		if total.Relation == "eq" && len(all) >= total.Value {
			break
		}
	}

	truncated := total.Truncated() || len(all) < total.Value
	if truncated {
		// Loud, not fatal: the capture is real but incomplete, and the fix is
		// operational — narrower date windows — not a retry.
		deps.Log.Warn("sec: search window truncated by the result cap",
			"query", queryName, "since", since.Format("2006-01-02"), "until", until.Format("2006-01-02"),
			"retrieved", len(all), "total", total.Value, "relation", total.Relation,
			"fix", "split the window into narrower date ranges")
	}

	merged := Response{Took: took, Hits: HitsEnvelope{Total: total, Hits: all}}
	body, err := json.Marshal(&merged)
	if err != nil {
		return core.Result{}, fmt.Errorf("sec: encoding merged search response: %w", err)
	}
	if fetched.IsZero() {
		fetched = now
	}
	key := artifactKey(RawSearch, queryName+".json", fetched, body)

	parseJob := c.job(core.KindParse, mergeParams(job.Params, map[string]string{
		ParamArtifact:  key,
		ParamURL:       firstURL,
		ParamFetchedAt: fetched.UTC().Format(time.RFC3339),
	}), job.Priority)

	if job.Params[ParamForce] != "true" {
		exists, err := deps.Store.Exists(ctx, key)
		if err != nil {
			return core.Result{}, fmt.Errorf("sec: checking %s: %w", key, err)
		}
		if exists {
			return core.Result{
				ArtifactKeys: []string{key},
				NotModified:  true,
				NextJobs:     []core.Job{parseJob},
				Notes:        "artifact already stored; re-parsing is idempotent",
			}, nil
		}
	}
	meta := map[string]string{
		"source":     Source,
		"query":      queryName,
		"phrase":     phrase,
		"forms":      strings.Join(forms, ","),
		"since":      since.Format("2006-01-02"),
		"until":      until.Format("2006-01-02"),
		"source_url": firstURL,
		"fetched_at": fetched.UTC().Format(time.RFC3339),
		"sha256":     records.HashBytes(body),
	}
	if err := deps.Store.Put(ctx, key, bytes.NewReader(body), meta); err != nil {
		return core.Result{}, fmt.Errorf("sec: storing %s: %w", key, err)
	}
	notes := fmt.Sprintf("query %s: %d hits over %s..%s",
		queryName, len(all), since.Format("2006-01-02"), until.Format("2006-01-02"))
	if truncated {
		notes += fmt.Sprintf("; WARNING truncated at %d of %d%s hits — narrow the window",
			len(all), total.Value, gteSuffix(total))
	}
	return core.Result{
		ArtifactKeys: []string{key},
		NextJobs:     []core.Job{parseJob},
		Notes:        notes,
	}, nil
}

// fetchDocument retrieves one hit document from /Archives and stores it
// verbatim for downstream NLP. It exists only behind [ParamFetchDocuments] or
// a directly enqueued job — never as default fan-out.
func (c *Crawler) fetchDocument(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	u := job.Params[ParamURL]
	if u == "" {
		return core.Result{}, fmt.Errorf("sec: document fetch has no %s param", ParamURL)
	}
	// Only the explicitly robots-allowed prefix is ever fetched. A poisoned or
	// mangled job must not turn this crawler into a generic fetcher.
	if !strings.HasPrefix(u, strings.TrimSuffix(c.archiveBase, "/")+"/edgar/data/") {
		return core.Result{}, fmt.Errorf("%w: %q is outside %s/edgar/data/", ErrBadArchivePath, u, c.archiveBase)
	}
	resp, err := deps.HTTP.Do(ctx, core.Request{
		URL:            u,
		ConditionalKey: Source + ":doc:" + u,
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("sec: fetching document %s: %w", u, err)
	}
	if resp.NotModified {
		return core.Result{NotModified: true, Notes: "document unchanged (304)"}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return core.Result{}, fmt.Errorf("sec: fetching document %s: status %d", u, resp.StatusCode)
	}
	fetched := resp.FetchedAt
	if fetched.IsZero() {
		fetched = deps.Clock.Now()
	}
	key := artifactKey(RawDocument, documentFilename(u), fetched, resp.Body)
	if job.Params[ParamForce] != "true" {
		exists, err := deps.Store.Exists(ctx, key)
		if err != nil {
			return core.Result{}, fmt.Errorf("sec: checking %s: %w", key, err)
		}
		if exists {
			return core.Result{ArtifactKeys: []string{key}, NotModified: true,
				Notes: "document already stored"}, nil
		}
	}
	meta := map[string]string{
		"source":     Source,
		"hit":        job.Params[ParamHitID],
		"query":      job.Params[ParamQuery],
		"source_url": u,
		"fetched_at": fetched.UTC().Format(time.RFC3339),
		"sha256":     records.HashBytes(resp.Body),
	}
	if err := deps.Store.Put(ctx, key, bytes.NewReader(resp.Body), meta); err != nil {
		return core.Result{}, fmt.Errorf("sec: storing %s: %w", key, err)
	}
	return core.Result{
		ArtifactKeys: []string{key},
		Notes:        fmt.Sprintf("stored %d bytes for hit %s", len(resp.Body), job.Params[ParamHitID]),
	}, nil
}

// parse turns a stored search capture into [DatasetHits] records and advances
// the query's checkpoint.
func (c *Crawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key := job.Params[ParamArtifact]
	if key == "" {
		return core.Result{}, fmt.Errorf("sec: parse job has no %s param", ParamArtifact)
	}
	rc, err := deps.Store.Get(ctx, key)
	if err != nil {
		return core.Result{}, fmt.Errorf("sec: reading artifact %s: %w", key, err)
	}
	defer rc.Close() //nolint:errcheck // read-only
	body, err := io.ReadAll(rc)
	if err != nil {
		return core.Result{}, fmt.Errorf("sec: reading artifact %s: %w", key, err)
	}
	srcURL, fetchedAt, meta := c.provenance(ctx, job, key, deps)

	queryName := job.Params[ParamQuery]
	if queryName == "" {
		queryName = meta["query"]
	}
	if queryName == "" {
		// The query name is half the natural key; guessing one would silently
		// re-key every record in the artifact.
		return core.Result{}, fmt.Errorf("sec: parse job for %s has no %s in params or metadata", key, ParamQuery)
	}
	spec, inCatalog := c.specByName(queryName)
	if !inCatalog {
		spec = QuerySpec{
			Name:   queryName,
			Phrase: firstNonEmpty(job.Params[ParamPhrase], meta["phrase"]),
			Forms:  splitForms(firstNonEmpty(job.Params[ParamForms], meta["forms"])),
		}
	}

	decoded, err := DecodeResponse(body)
	if err != nil {
		return core.Result{}, fmt.Errorf("sec: artifact %s: %w", key, err)
	}

	b := records.Builder{
		Source:        Source,
		Dataset:       DatasetHits,
		SourceURL:     srcURL,
		ArtifactKey:   key,
		FetchedAt:     fetchedAt,
		SchemaVersion: SchemaVersion,
	}
	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source:    Source,
		Dataset:   DatasetHits,
		Partition: fetchedAt,
		// Every catalog query fetched in one pass lands in the same partition,
		// so the writers must not share part keys.
		Discriminator: records.DiscriminatorFromKey(key),
		Meta: map[string]string{
			"query":        queryName,
			"artifact_key": key,
		},
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("sec: creating batch writer: %w", err)
	}
	defer w.Close(ctx) //nolint:errcheck // idempotent; the success path checks it

	var (
		maxFileDate time.Time
		docJobs     []core.Job
		dupes       int
	)
	seen := map[string]bool{}
	wantDocs := job.Params[ParamFetchDocuments] == "true"
	for _, h := range decoded.Hits.Hits {
		rec := NewHitRecord(spec, h, c.archiveBase)
		id := strings.Join(rec.NaturalKey(), "\x1f")
		if seen[id] {
			dupes++
			continue
		}
		seen[id] = true
		observed := rec.ObservedAt()
		if observed.After(maxFileDate) {
			maxFileDate = observed
		}
		env, err := b.Envelope(rec.NaturalKey(), observed, rec)
		if err != nil {
			return core.Result{}, fmt.Errorf("sec: building envelope for %s: %w", h.ID, err)
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, err
		}
		if wantDocs && rec.ArchiveURL != "" && len(docJobs) < c.maxDocJobs {
			docJobs = append(docJobs, c.job(core.KindFetch, map[string]string{
				ParamTarget: TargetDocument,
				ParamQuery:  queryName,
				ParamHitID:  rec.HitID,
				ParamURL:    rec.ArchiveURL,
			}, job.Priority))
		}
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("sec: finalising records: %w", err)
	}

	notes := fmt.Sprintf("query %s: %d of %d hits", queryName, w.Count(), decoded.Hits.Total.Value)
	if dupes > 0 {
		notes += fmt.Sprintf(", %d duplicates collapsed", dupes)
	}
	if wantDocs {
		notes += fmt.Sprintf(", %d document fetches enqueued (cap %d)", len(docJobs), c.maxDocJobs)
	}

	// Only catalog queries advance a cursor: an ad-hoc window belongs to the
	// caller that asked for it, and must not move the incremental crawl.
	if inCatalog && deps.State != nil {
		state, err := c.loadState(ctx, deps)
		if err != nil {
			return core.Result{}, err
		}
		state.Set(state.Get(queryName).Advanced(maxFileDate, w.Count(), deps.Clock.Now()))
		encoded, err := state.Encode()
		if err != nil {
			return core.Result{}, err
		}
		if err := deps.State.PutCheckpoint(ctx, Source, encoded); err != nil {
			return core.Result{}, fmt.Errorf("sec: saving checkpoint: %w", err)
		}
		notes += fmt.Sprintf(", cursor file_date=%s", maxFileDate.Format("2006-01-02"))
	}

	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		NextJobs:    docJobs,
		Notes:       notes,
	}, nil
}

// loadState reads the persisted cursor set. A missing state store is not an
// error: a one-shot replay has no cursor to keep.
func (c *Crawler) loadState(ctx context.Context, deps core.Deps) (*CheckpointState, error) {
	if deps.State == nil {
		return &CheckpointState{Version: 1, Queries: map[string]Checkpoint{}}, nil
	}
	raw, err := deps.State.GetCheckpoint(ctx, Source)
	if err != nil {
		return nil, fmt.Errorf("sec: loading checkpoint: %w", err)
	}
	return LoadCheckpointState(raw)
}

// windowFromParams resolves a file_date window: explicit params win, otherwise
// the default lookback ending now.
func (c *Crawler) windowFromParams(job core.Job, now time.Time) (since, until time.Time, err error) {
	since = now.AddDate(0, 0, -c.lookback)
	until = now
	if s := job.Params[ParamSince]; s != "" {
		since, err = time.Parse("2006-01-02", s)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("sec: invalid %s %q, want YYYY-MM-DD: %w", ParamSince, s, err)
		}
	}
	if s := job.Params[ParamUntil]; s != "" {
		until, err = time.Parse("2006-01-02", s)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("sec: invalid %s %q, want YYYY-MM-DD: %w", ParamUntil, s, err)
		}
	}
	if until.Before(since) {
		return time.Time{}, time.Time{}, fmt.Errorf("sec: %s %s is before %s %s",
			ParamUntil, until.Format("2006-01-02"), ParamSince, since.Format("2006-01-02"))
	}
	return since, until, nil
}

// provenance recovers the source URL and fetch time for a parse job, and
// returns the artifact metadata for param fallbacks.
func (c *Crawler) provenance(ctx context.Context, job core.Job, key string, deps core.Deps) (string, time.Time, map[string]string) {
	meta := map[string]string{}
	if m, err := deps.Store.Meta(ctx, key); err == nil && m != nil {
		meta = m
	}
	srcURL := firstNonEmpty(job.Params[ParamURL], meta["source_url"])
	var fetchedAt time.Time
	for _, s := range []string{job.Params[ParamFetchedAt], meta["fetched_at"]} {
		if s == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			fetchedAt = t
			break
		}
	}
	if fetchedAt.IsZero() {
		fetchedAt = deps.Clock.Now()
		deps.Log.Warn("sec: no fetch time on job or artifact metadata; using the clock", "artifact", key)
	}
	return srcURL, fetchedAt, meta
}

// specByName resolves a query name against this crawler's configured catalog.
func (c *Crawler) specByName(name string) (QuerySpec, bool) {
	for _, q := range c.queries {
		if q.Name == name {
			return q, true
		}
	}
	return QuerySpec{}, false
}

func (c *Crawler) job(kind core.JobKind, params map[string]string, priority int) core.Job {
	return core.Job{
		ID:       JobID(kind, params),
		Source:   Source,
		Kind:     kind,
		Params:   params,
		Priority: priority,
	}
}

// JobID returns the deterministic identifier for a job. Equal params in any
// map iteration order produce the same ID.
func JobID(kind core.JobKind, params map[string]string) string {
	parts := make([]string, 0, len(params)*2)
	for _, k := range slices.Sorted(maps.Keys(params)) {
		parts = append(parts, k, params[k])
	}
	return records.RecordID(Source, string(kind), parts...)
}

// artifactKey follows the raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/{hash}-{name}
// layout from docs/ARCHITECTURE.md.
func artifactKey(dataset, name string, fetchedAt time.Time, body []byte) string {
	sum := records.HashBytes(body)
	d := fetchedAt.UTC()
	return fmt.Sprintf("raw/%s/%s/%04d/%02d/%02d/%s-%s",
		Source, dataset, d.Year(), int(d.Month()), d.Day(), sum[:12], safeFilename(name))
}

// safeFilename reduces a name to a single safe key segment. Document names
// come from search results — external input — so anything that could escape
// the prefix is replaced rather than trusted.
func safeFilename(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-")
	if out == "" {
		return "artifact"
	}
	if len(out) > 120 {
		out = strings.Trim(out[:120], ".-")
	}
	return out
}

// documentFilename extracts the last path segment of an archive URL for the
// artifact key.
func documentFilename(u string) string {
	if p, err := url.Parse(u); err == nil {
		if i := strings.LastIndex(p.Path, "/"); i >= 0 && i+1 < len(p.Path) {
			return p.Path[i+1:]
		}
	}
	return "document"
}

// mergeParams overlays extra onto a copy of base.
func mergeParams(base, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	maps.Copy(out, base)
	maps.Copy(out, extra)
	return out
}

func splitForms(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func gteSuffix(t Total) string {
	if t.Relation == "gte" {
		return "+"
	}
	return ""
}
