package ferc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// Job parameter keys.
const (
	// ParamDataset is this package's stable dataset key (see [DatasetSpec.Key]).
	ParamDataset = "dataset"
	// ParamDatasetID is the numeric identifier resolved at discovery time. It
	// is carried for provenance only; nothing resolves work from it.
	ParamDatasetID = "dataset_id"
	// ParamURL is the absolute URL fetched.
	ParamURL = "url"
	// ParamArtifact is the object-store key of the stored raw bytes.
	ParamArtifact = "artifact"
	// ParamFetchedAt is the RFC3339 fetch time.
	ParamFetchedAt = "fetched_at"
	// ParamForce disables the not-modified short circuit when "true".
	ParamForce = "force"
	// ParamDocketPrefix scopes an eLibrary docket feed, e.g. "QF26".
	ParamDocketPrefix = "docket_prefix"
	// ParamSince and ParamUntil bound an eLibrary date window, "YYYY-MM-DD".
	ParamSince = "since"
	ParamUntil = "until"
	// ParamTarget selects what a discover job enumerates: "datasets" or
	// "elibrary". Empty means both.
	ParamTarget = "target"
)

// Discovery targets.
const (
	TargetDatasets = "datasets"
	TargetELibrary = "elibrary"
)

// Record dataset names.
const (
	DatasetOwnershipEdges = "ownership_edge"
	DatasetCompanies      = "company"
	DatasetFacilities     = "form556_facility"
	DatasetELibraryDocs   = "elibrary_document"
)

// DefaultELibraryLookbackDays is how far back a docket feed reaches when a job
// supplies no window. FERC filings are indexed within a day or two, so a week
// absorbs a missed run without re-ingesting a month.
const DefaultELibraryLookbackDays = 7

// Config configures a [Crawler]. The zero value is usable for everything except
// bulk dataset downloads, which need [Config.APIKey].
type Config struct {
	// CatalogURL overrides [DefaultCatalogURL].
	CatalogURL string
	// APIBase overrides [DefaultAPIBase].
	APIBase string
	// APIKey authenticates bulk-data downloads.
	//
	// Required as of 2026-08-05: every path under api.data.ferc.gov/v1/ answers
	// an unauthenticated request with 403 API_KEY_MISSING. Keys are free; see
	// [APIKeySignupURL]. Without one, dataset discovery still works — the
	// catalog is open — and fetches fail with [ErrAPIKeyRequired].
	APIKey string
	// DownloadPathTemplate overrides [DefaultDownloadPathTemplate]. It exists
	// because the exact download route could not be confirmed without a key,
	// so an operator who has one can correct it in configuration.
	DownloadPathTemplate string
	// ELibraryBase overrides [DefaultELibraryBase].
	ELibraryBase string
	// Datasets restricts the crawl. Empty means every spec in [DatasetSpecs].
	Datasets []string
	// DocketPrefixes are the eLibrary docket prefixes to poll. Empty means the
	// qualifying-facility and market-based-rate prefixes for the current year.
	DocketPrefixes []string
	// ELibraryLookbackDays overrides [DefaultELibraryLookbackDays].
	ELibraryLookbackDays int
}

// Crawler implements core.Crawler for FERC. It is stateless and safe for
// concurrent use.
type Crawler struct {
	catalogURL   string
	apiBase      string
	apiKey       string
	pathTemplate string
	elibraryBase string
	specs        []DatasetSpec
	prefixes     []string
	lookbackDays int
}

var _ core.Crawler = (*Crawler)(nil)

// New returns a crawler configured by cfg.
func New(cfg Config) *Crawler {
	c := &Crawler{
		catalogURL:   strings.TrimSpace(cfg.CatalogURL),
		apiBase:      strings.TrimSuffix(cfg.APIBase, "/"),
		apiKey:       strings.TrimSpace(cfg.APIKey),
		pathTemplate: cfg.DownloadPathTemplate,
		elibraryBase: strings.TrimSuffix(cfg.ELibraryBase, "/"),
		prefixes:     slices.Clone(cfg.DocketPrefixes),
		lookbackDays: cfg.ELibraryLookbackDays,
	}
	if c.catalogURL == "" {
		c.catalogURL = DefaultCatalogURL
	}
	if c.apiBase == "" {
		c.apiBase = DefaultAPIBase
	}
	if c.pathTemplate == "" {
		c.pathTemplate = DefaultDownloadPathTemplate
	}
	if c.elibraryBase == "" {
		c.elibraryBase = DefaultELibraryBase
	}
	if c.lookbackDays <= 0 {
		c.lookbackDays = DefaultELibraryLookbackDays
	}
	if len(cfg.Datasets) == 0 {
		c.specs = DatasetSpecs()
	} else {
		for _, k := range cfg.Datasets {
			if s, ok := SpecByKey(k); ok {
				c.specs = append(c.specs, s)
			}
		}
	}
	return c
}

// Name returns the registry key, "ferc".
func (c *Crawler) Name() string { return Source }

// Seeds returns the discovery jobs that start a full crawl.
func (c *Crawler) Seeds() []core.Job {
	return []core.Job{
		c.job(core.KindDiscover, map[string]string{ParamTarget: TargetDatasets}, 0),
		c.job(core.KindDiscover, map[string]string{ParamTarget: TargetELibrary}, 5),
	}
}

// Handle executes one job.
func (c *Crawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(ctx, job, deps)
	case core.KindFetch:
		if job.Params[ParamTarget] == TargetELibrary {
			return c.fetchELibrary(ctx, job, deps)
		}
		return c.fetchDataset(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("ferc: unsupported job kind %q", job.Kind)
	}
}

// discover resolves dataset identifiers from the live catalog and enqueues the
// fetches.
func (c *Crawler) discover(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	target := job.Params[ParamTarget]
	var jobs []core.Job
	var notes []string

	if target == "" || target == TargetELibrary {
		jobs = append(jobs, c.elibraryJobs(job, deps)...)
		notes = append(notes, fmt.Sprintf("%d eLibrary docket feeds", len(jobs)))
	}
	if target == "" || target == TargetDatasets {
		datasetJobs, note, err := c.discoverDatasets(ctx, job, deps)
		if err != nil {
			return core.Result{Notes: note}, err
		}
		jobs = append(jobs, datasetJobs...)
		notes = append(notes, note)
	}
	if len(jobs) == 0 {
		return core.Result{}, fmt.Errorf("ferc: discovery target %q produced no work", target)
	}
	return core.Result{NextJobs: jobs, Notes: strings.Join(notes, "; ")}, nil
}

// discoverDatasets fetches the catalog and resolves every configured spec.
//
// Resolution is by name at runtime. FERC states that dataset identifiers may
// change, so a hardcoded 37 would eventually point at a different table and the
// crawl would ingest the wrong data under the right name — silently, because
// the row shape of a sibling table is similar enough to parse.
func (c *Crawler) discoverDatasets(ctx context.Context, job core.Job, deps core.Deps) ([]core.Job, string, error) {
	resp, err := deps.HTTP.Do(ctx, core.Request{
		URL:            c.catalogURL,
		ConditionalKey: Source + ":catalog",
	})
	if err != nil {
		return nil, "catalog fetch failed", fmt.Errorf("ferc: fetching the data catalog: %w", err)
	}
	catalog, err := ParseCatalog(resp.Body, c.catalogURL)
	if err != nil {
		return nil, "catalog unparseable", err
	}
	resolved, err := catalog.ResolveAll(c.specs)
	if err != nil {
		// A missing required dataset is fatal and loud, by design.
		return nil, fmt.Sprintf("resolved %d of %d datasets", len(resolved), len(c.specs)), err
	}

	jobs := make([]core.Job, 0, len(resolved))
	for _, spec := range c.specs {
		d, ok := resolved[spec.Key]
		if !ok {
			continue
		}
		params := map[string]string{
			ParamDataset:   spec.Key,
			ParamDatasetID: fmt.Sprint(d.DatasetID),
		}
		if u, err := DownloadURL(c.apiBase, c.pathTemplate, d, c.apiKey); err == nil {
			params[ParamURL] = u
		}
		if job.Params[ParamForce] == "true" {
			params[ParamForce] = "true"
		}
		jobs = append(jobs, c.job(core.KindFetch, params, job.Priority))
		deps.Log.Info("ferc: resolved dataset", "key", spec.Key, "catalog", d.String())
	}
	return jobs, fmt.Sprintf("resolved %d datasets from %s", len(jobs), c.catalogURL), nil
}

// elibraryJobs builds the docket-feed fetch jobs.
func (c *Crawler) elibraryJobs(job core.Job, deps core.Deps) []core.Job {
	now := deps.Clock.Now().UTC()
	since := job.Params[ParamSince]
	until := job.Params[ParamUntil]
	if since == "" {
		since = now.AddDate(0, 0, -c.lookbackDays).Format("2006-01-02")
	}
	if until == "" {
		until = now.Format("2006-01-02")
	}
	prefixes := c.prefixes
	if len(prefixes) == 0 {
		// QF is the qualifying-facility docket family and ER the market-based
		// rate one; together they are the two ownership regimes this package
		// crawls, scoped to the current filing year.
		yy := now.Format("06")
		prefixes = []string{"QF" + yy, "ER" + yy}
	}
	jobs := make([]core.Job, 0, len(prefixes))
	for _, p := range prefixes {
		jobs = append(jobs, c.job(core.KindFetch, map[string]string{
			ParamTarget:       TargetELibrary,
			ParamDocketPrefix: p,
			ParamSince:        since,
			ParamUntil:        until,
		}, job.Priority))
	}
	return jobs
}

// fetchDataset downloads one bulk export and stores it verbatim.
func (c *Crawler) fetchDataset(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key := job.Params[ParamDataset]
	spec, ok := SpecByKey(key)
	if !ok {
		return core.Result{}, fmt.Errorf("ferc: unknown dataset %q", key)
	}
	u := job.Params[ParamURL]
	if u == "" {
		return core.Result{}, fmt.Errorf("%w: dataset %s has no download URL; obtain a free key at %s",
			ErrAPIKeyRequired, spec.Key, APIKeySignupURL)
	}
	resp, err := deps.HTTP.Do(ctx, core.Request{
		URL:            u,
		Headers:        map[string]string{"X-Api-Key": c.apiKey},
		ConditionalKey: Source + ":" + spec.Key,
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("ferc: fetching %s: %w", spec.Key, err)
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return core.Result{}, fmt.Errorf("%w: %s answered %d; obtain a free key at %s",
			ErrAPIKeyRequired, redactKey(u), resp.StatusCode, APIKeySignupURL)
	}
	return c.store(ctx, spec.Key, DatasetOwnershipEdges, u, resp, job, deps, "json")
}

// fetchELibrary runs one docket-feed search and stores the response.
func (c *Crawler) fetchELibrary(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	prefix := job.Params[ParamDocketPrefix]
	from, to, err := window(job, deps)
	if err != nil {
		return core.Result{}, err
	}
	client := NewELibraryClient(c.elibraryBase, deps.HTTP)
	resp, searchErr := client.NewDockets(ctx, prefix, from, to)
	if searchErr != nil && !errors.Is(searchErr, ErrELibraryNoResults) {
		return core.Result{}, searchErr
	}
	if errors.Is(searchErr, ErrELibraryNoResults) {
		// Surfaced, not swallowed: anonymous AdvancedSearch calls were observed
		// returning success=true with zero hits for queries the web UI answers
		// with thousands of documents. A silent empty feed would look healthy.
		deps.Log.Warn("ferc: eLibrary returned zero hits with success=true",
			"docket_prefix", prefix, "since", from.Format("2006-01-02"), "until", to.Format("2006-01-02"),
			"note", "verify against the web UI before trusting an empty docket feed")
	}

	body, err := json.Marshal(resp)
	if err != nil {
		return core.Result{}, fmt.Errorf("ferc: encoding eLibrary response: %w", err)
	}
	synth := &core.Response{
		StatusCode: 200,
		Body:       body,
		FinalURL:   client.SearchURL(),
		FetchedAt:  deps.Clock.Now(),
		Headers:    map[string]string{"Content-Type": "application/json"},
	}
	res, err := c.store(ctx, "elibrary_"+strings.ToLower(prefix), DatasetELibraryDocs,
		client.SearchURL(), synth, job, deps, "json")
	if err != nil {
		return res, err
	}
	if errors.Is(searchErr, ErrELibraryNoResults) {
		res.Notes += "; WARNING zero hits with success=true"
	}
	return res, nil
}

// store writes raw bytes and enqueues the parse job.
func (c *Crawler) store(ctx context.Context, datasetKey, recordDataset, u string,
	resp *core.Response, job core.Job, deps core.Deps, ext string) (core.Result, error) {

	fetchedAt := resp.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = deps.Clock.Now()
	}
	key := artifactKey(datasetKey, ext, fetchedAt, resp.Body)

	parseJob := c.job(core.KindParse, map[string]string{
		ParamDataset:   datasetKey,
		ParamArtifact:  key,
		ParamURL:       u,
		ParamFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
		ParamTarget:    job.Params[ParamTarget],
	}, job.Priority)

	if job.Params[ParamForce] != "true" {
		exists, err := deps.Store.Exists(ctx, key)
		if err != nil {
			return core.Result{}, fmt.Errorf("ferc: checking %s: %w", key, err)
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
		"dataset":    datasetKey,
		"record_set": recordDataset,
		"source_url": redactKey(u),
		"fetched_at": fetchedAt.UTC().Format(time.RFC3339),
		"sha256":     records.HashBytes(resp.Body),
	}
	if err := deps.Store.Put(ctx, key, bytes.NewReader(resp.Body), meta); err != nil {
		return core.Result{}, fmt.Errorf("ferc: storing %s: %w", key, err)
	}
	return core.Result{
		ArtifactKeys: []string{key},
		NotModified:  resp.NotModified,
		NextJobs:     []core.Job{parseJob},
		Notes:        fmt.Sprintf("stored %d bytes for %s", len(resp.Body), datasetKey),
	}, nil
}

// parse turns a stored artifact into records.
func (c *Crawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	datasetKey := job.Params[ParamDataset]
	if datasetKey == "" {
		return core.Result{}, fmt.Errorf("ferc: parse job has no %s param", ParamDataset)
	}
	key := job.Params[ParamArtifact]
	if key == "" {
		return core.Result{}, fmt.Errorf("ferc: parse job has no %s param", ParamArtifact)
	}
	rc, err := deps.Store.Get(ctx, key)
	if err != nil {
		return core.Result{}, fmt.Errorf("ferc: reading artifact %s: %w", key, err)
	}
	defer rc.Close() //nolint:errcheck // read-only
	body, err := io.ReadAll(rc)
	if err != nil {
		return core.Result{}, fmt.Errorf("ferc: reading artifact %s: %w", key, err)
	}
	srcURL, fetchedAt := c.provenance(ctx, job, key, deps)

	if strings.HasPrefix(datasetKey, "elibrary_") {
		return c.parseELibrary(ctx, body, datasetKey, srcURL, key, fetchedAt, deps)
	}
	return c.ParseDatasetBytes(ctx, ParseInput{
		Body:        body,
		DatasetKey:  datasetKey,
		SourceURL:   srcURL,
		ArtifactKey: key,
		FetchedAt:   fetchedAt,
	}, deps)
}

// ParseInput describes one parse of one stored FERC export.
type ParseInput struct {
	Body        []byte
	DatasetKey  string
	SourceURL   string
	ArtifactKey string
	FetchedAt   time.Time
	// ObservedAt is the source's own notion of when the facts were true. FERC's
	// bulk exports carry no publication date, so a caller that knows one should
	// pass it; zero is acceptable and means "unknown".
	ObservedAt time.Time
}

// ParseDatasetBytes decodes a FERC export and writes record batches.
//
// Records are emitted in file order, so re-parsing unchanged bytes produces
// byte-identical batches and identical RecordIDs.
func (c *Crawler) ParseDatasetBytes(ctx context.Context, in ParseInput, deps core.Deps) (core.Result, error) {
	res, err := ParseDataset(in.DatasetKey, in.Body)
	if err != nil {
		return core.Result{}, err
	}
	for i, w := range res.Warnings {
		if i >= 50 {
			deps.Log.Warn("ferc: further parse warnings suppressed",
				"dataset", in.DatasetKey, "total", len(res.Warnings))
			break
		}
		deps.Log.Warn("ferc: parse warning", "dataset", in.DatasetKey, "detail", w.String())
	}

	dataset := DatasetOwnershipEdges
	switch in.DatasetKey {
	case SpecCIDListing.Key:
		dataset = DatasetCompanies
	case SpecForm556Main.Key:
		dataset = DatasetFacilities
	}

	w, b, err := c.writer(dataset, in, deps)
	if err != nil {
		return core.Result{}, err
	}
	defer w.Close(ctx) //nolint:errcheck // idempotent; the success path checks it

	seen := map[string]bool{}
	var dupes int
	write := func(naturalKey []string, payload any) error {
		id := strings.Join(naturalKey, "\x1f")
		if seen[id] {
			dupes++
			return nil
		}
		seen[id] = true
		env, err := b.Envelope(naturalKey, in.ObservedAt, payload)
		if err != nil {
			return fmt.Errorf("ferc: building envelope: %w", err)
		}
		return w.Write(ctx, env)
	}

	for _, e := range res.Edges {
		if err := write(e.NaturalKey(), e); err != nil {
			return core.Result{}, err
		}
	}
	for _, co := range res.Companies {
		if err := write(co.NaturalKey(), co); err != nil {
			return core.Result{}, err
		}
	}
	for _, f := range res.Facilities {
		if err := write(f.NaturalKey(), f); err != nil {
			return core.Result{}, err
		}
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("ferc: finalising records: %w", err)
	}

	notes := fmt.Sprintf("dataset %s: %d rows, %d edges, %d companies, %d facilities, %d warnings",
		in.DatasetKey, res.Rows, len(res.Edges), len(res.Companies), len(res.Facilities), len(res.Warnings))
	if dupes > 0 {
		notes += fmt.Sprintf(", %d duplicate keys collapsed", dupes)
	}
	return core.Result{RecordKeys: w.Keys(), RecordCount: w.Count(), Notes: notes}, nil
}

// parseELibrary decodes a stored eLibrary search response into document records.
func (c *Crawler) parseELibrary(ctx context.Context, body []byte, datasetKey, srcURL, artifactKey string,
	fetchedAt time.Time, deps core.Deps) (core.Result, error) {

	var resp ELibraryResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return core.Result{}, fmt.Errorf("ferc: decoding stored eLibrary response: %w", err)
	}
	in := ParseInput{DatasetKey: datasetKey, SourceURL: srcURL, ArtifactKey: artifactKey, FetchedAt: fetchedAt}
	w, b, err := c.writer(DatasetELibraryDocs, in, deps)
	if err != nil {
		return core.Result{}, err
	}
	defer w.Close(ctx) //nolint:errcheck // idempotent

	for _, hit := range resp.SearchHits {
		observed, _ := time.Parse("2006-01-02", strings.TrimSpace(hit.DocketFilingDate))
		env, err := b.Envelope(hit.NaturalKey(), observed, hit)
		if err != nil {
			return core.Result{}, fmt.Errorf("ferc: building eLibrary envelope: %w", err)
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, err
		}
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("ferc: finalising eLibrary records: %w", err)
	}
	notes := fmt.Sprintf("%s: %d of %d hits", datasetKey, len(resp.SearchHits), resp.TotalHits)
	if resp.TotalHits == 0 {
		notes += "; WARNING zero hits — verify against the eLibrary web UI"
	}
	return core.Result{RecordKeys: w.Keys(), RecordCount: w.Count(), Notes: notes}, nil
}

// writer builds the batch writer and envelope builder for a record dataset.
func (c *Crawler) writer(dataset string, in ParseInput, deps core.Deps) (*records.BatchWriter, records.Builder, error) {
	b := records.Builder{
		Source:        Source,
		Dataset:       dataset,
		SourceURL:     in.SourceURL,
		ArtifactKey:   in.ArtifactKey,
		FetchedAt:     in.FetchedAt,
		SchemaVersion: SchemaVersion,
	}
	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source:    Source,
		Dataset:   dataset,
		Partition: in.FetchedAt,
		// Several FERC dataset keys share one record dataset — the four
		// ownership exports all write ownership_edge, and both eLibrary docket
		// prefixes write elibrary_document — and they are fetched in one pass,
		// so they share a partition on every run, not just on a backfill.
		Discriminator: records.DiscriminatorFromKey(in.ArtifactKey),
		Meta: map[string]string{
			"ferc_dataset": in.DatasetKey,
			"artifact_key": in.ArtifactKey,
		},
	})
	if err != nil {
		return nil, b, fmt.Errorf("ferc: creating batch writer: %w", err)
	}
	return w, b, nil
}

// BuildGraph parses several exports and assembles an ownership graph from them.
//
// This is the entry point for the resolver: hand it the Form 556 direct and
// upstream exports plus the MBR entity and generation-asset exports, and the
// returned graph answers [Graph.Resolve] across both regimes.
func BuildGraph(exports map[string][]byte) (*Graph, []ParseWarning, error) {
	g := NewGraph()
	var warnings []ParseWarning
	// Sort for determinism: insertion order affects nothing about correctness,
	// but it does affect which spelling wins DisplayName ties.
	for _, key := range slices.Sorted(maps.Keys(exports)) {
		res, err := ParseDataset(key, exports[key])
		if err != nil {
			return nil, warnings, err
		}
		g.AddEdges(res.Edges...)
		warnings = append(warnings, res.Warnings...)
	}
	return g, warnings, nil
}

// provenance recovers the source URL and fetch time for a parse job.
func (c *Crawler) provenance(ctx context.Context, job core.Job, key string, deps core.Deps) (string, time.Time) {
	srcURL := job.Params[ParamURL]
	var fetchedAt time.Time
	if s := job.Params[ParamFetchedAt]; s != "" {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			fetchedAt = t
		}
	}
	if srcURL == "" || fetchedAt.IsZero() {
		if meta, err := deps.Store.Meta(ctx, key); err == nil {
			if srcURL == "" {
				srcURL = meta["source_url"]
			}
			if fetchedAt.IsZero() {
				if t, err := time.Parse(time.RFC3339, meta["fetched_at"]); err == nil {
					fetchedAt = t
				}
			}
		}
	}
	if fetchedAt.IsZero() {
		fetchedAt = deps.Clock.Now()
		deps.Log.Warn("ferc: no fetch time on job or artifact metadata; using the clock", "artifact", key)
	}
	return redactKey(srcURL), fetchedAt
}

// window resolves an eLibrary date range from job params.
func window(job core.Job, deps core.Deps) (time.Time, time.Time, error) {
	now := deps.Clock.Now().UTC()
	to := now
	from := now.AddDate(0, 0, -DefaultELibraryLookbackDays)
	if s := job.Params[ParamSince]; s != "" {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("ferc: invalid %s %q, want YYYY-MM-DD: %w", ParamSince, s, err)
		}
		from = t
	}
	if s := job.Params[ParamUntil]; s != "" {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("ferc: invalid %s %q, want YYYY-MM-DD: %w", ParamUntil, s, err)
		}
		to = t
	}
	if to.Before(from) {
		return time.Time{}, time.Time{}, fmt.Errorf("ferc: %s %s is before %s %s",
			ParamUntil, to.Format("2006-01-02"), ParamSince, from.Format("2006-01-02"))
	}
	return from, to, nil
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

// JobID returns the deterministic identifier for a job.
//
// The api_key is stripped from any URL before hashing, so a key rotation does
// not change every job identity — and so a key never reaches a log line that
// prints a job ID's inputs.
func JobID(kind core.JobKind, params map[string]string) string {
	parts := make([]string, 0, len(params)*2)
	for _, k := range slices.Sorted(maps.Keys(params)) {
		v := params[k]
		if k == ParamURL {
			v = redactKey(v)
		}
		parts = append(parts, k, v)
	}
	return records.RecordID(Source, string(kind), parts...)
}

// artifactKey follows the documented raw/ layout.
func artifactKey(datasetKey, ext string, fetchedAt time.Time, body []byte) string {
	sum := records.HashBytes(body)
	d := fetchedAt.UTC()
	return fmt.Sprintf("raw/ferc/%s/%04d/%02d/%02d/%s-%s.%s",
		datasetKey, d.Year(), int(d.Month()), d.Day(), sum[:12], datasetKey, ext)
}

// redactKey removes an api_key query parameter from a URL.
//
// FERC keys are credentials. They must not reach an artifact's stored metadata,
// an emitted record's SourceURL, an error message or a job ID — all four of
// which are read by humans and two of which are shipped downstream as the
// provenance the product claim rests on.
func redactKey(u string) string {
	const marker = "api_key="
	i := strings.Index(u, marker)
	if i < 0 {
		return u
	}
	end := strings.IndexAny(u[i+len(marker):], "&")
	if end < 0 {
		return u[:i+len(marker)] + "REDACTED"
	}
	return u[:i+len(marker)] + "REDACTED" + u[i+len(marker)+end:]
}
