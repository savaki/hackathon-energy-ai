package eia

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
	"github.com/matt/energy-crawler/internal/parse/xlsx"
)

// Source is the registry name of the EIA-860M crawler.
const Source = "eia.860m"

// SheetPlanned is the inventory of generators that are not yet operating. It is
// the sheet that matters for origination: 23 columns, header on row 3.
const SheetPlanned = "Planned"

// SheetOperating is the inventory of operating generators. It shares the first
// 18 columns with SheetPlanned and adds operating and retirement dates, so the
// same row parser handles it.
const SheetOperating = "Operating"

// Sheets that exist in the workbook but must not be confused with the national
// ones: EIA publishes Puerto Rico separately under a _PR suffix.
const (
	SheetPlannedPR   = "Planned_PR"
	SheetOperatingPR = "Operating_PR"
)

// DefaultBaseURL is the directory EIA publishes the monthly workbook in.
//
// Only the most recent release is served here. Requesting an earlier month
// returns a 301 to an HTML index rather than the file, which is why
// [Crawler.Handle] verifies the response is really a workbook before storing
// it — an HTML page saved under an .xlsx key is a fixture that fails much
// later, in a parse job, for a reason that looks like a parser bug.
const DefaultBaseURL = "https://www.eia.gov/electricity/data/eia860m/xls"

// DefaultLookbackMonths is how many candidate releases discovery probes,
// counting back from the current month. EIA publishes with roughly a two-month
// lag, and the file name is derived from the report month, so a fixed URL is
// not enough to find the current release.
const DefaultLookbackMonths = 4

// ERCO is the Balancing Authority Code for the ERCOT interconnection.
const ERCO = "ERCO"

// Job parameter keys. They are exported because the CLI and the Lambda handler
// construct jobs directly when replaying a single artifact.
const (
	// ParamRelease is the "YYYY-MM" release identifier.
	ParamRelease = "release"
	// ParamURL is the absolute URL of the workbook.
	ParamURL = "url"
	// ParamArtifact is the object-store key of the stored workbook.
	ParamArtifact = "artifact"
	// ParamSheet is the workbook sheet a parse job should read.
	ParamSheet = "sheet"
	// ParamFetchedAt is RFC3339 fetch time, carried so a parse job's records
	// report the fetch that produced them even if object metadata is lost.
	ParamFetchedAt = "fetched_at"
	// ParamForce disables the not-modified short circuit when set to "true".
	ParamForce = "force"
)

// ErrNotAWorkbook is returned when a URL that should serve an .xlsx served
// something else. EIA answers a request for a superseded month with a redirect
// to an HTML index, so this is an expected outcome of discovery, not a fault.
var ErrNotAWorkbook = errors.New("eia: response is not an xlsx workbook")

// Config configures a [Crawler]. The zero value is the verified production
// configuration: the canonical EIA URL, the Planned sheet, and an ERCOT filter.
type Config struct {
	// BaseURL overrides [DefaultBaseURL]. No trailing slash.
	BaseURL string
	// Sheets selects which inventory sheets to parse. Empty means
	// [SheetPlanned] only. Naming a _PR sheet is allowed but must be
	// deliberate: those are Puerto Rico, not a superset of the national sheet.
	Sheets []string
	// BalancingAuthorities restricts emitted records to these codes. Empty
	// means [ERCO]; pass [AllBalancingAuthorities] for no filter at all.
	BalancingAuthorities []string
	// LookbackMonths is how many candidate releases discovery probes. Zero
	// means [DefaultLookbackMonths]; negative is treated as zero probes, which
	// makes discovery a no-op rather than an error.
	LookbackMonths int
	// MaxWarningsLogged bounds per-artifact warning logging so one malformed
	// release cannot fill a log budget. Zero means 50.
	MaxWarningsLogged int
}

// AllBalancingAuthorities disables the balancing-authority filter when passed
// in [Config.BalancingAuthorities]. It is a distinct sentinel because an empty
// slice already means "use the default", and silently treating nil as "keep
// everything" would quietly quadruple the record count.
var AllBalancingAuthorities = []string{"*"}

// Crawler implements core.Crawler for EIA-860M. It is stateless and safe for
// concurrent use.
type Crawler struct {
	baseURL  string
	sheets   []string
	baFilter map[string]bool // nil means keep everything
	lookback int
	maxWarns int
}

// compile-time assertion that the contract is satisfied.
var _ core.Crawler = (*Crawler)(nil)

// New returns a crawler configured by cfg. Invalid values fall back to the
// documented defaults rather than producing a broken crawler, matching the
// convention set by internal/fetch.
func New(cfg Config) *Crawler {
	c := &Crawler{
		baseURL:  strings.TrimSuffix(cfg.BaseURL, "/"),
		sheets:   slices.Clone(cfg.Sheets),
		lookback: cfg.LookbackMonths,
		maxWarns: cfg.MaxWarningsLogged,
	}
	if c.baseURL == "" {
		c.baseURL = DefaultBaseURL
	}
	if len(c.sheets) == 0 {
		c.sheets = []string{SheetPlanned}
	}
	if cfg.LookbackMonths == 0 {
		c.lookback = DefaultLookbackMonths
	}
	if c.lookback < 0 {
		c.lookback = 0
	}
	if c.maxWarns <= 0 {
		c.maxWarns = 50
	}
	bas := cfg.BalancingAuthorities
	if len(bas) == 0 {
		bas = []string{ERCO}
	}
	if !slices.Equal(bas, AllBalancingAuthorities) {
		c.baFilter = make(map[string]bool, len(bas))
		for _, ba := range bas {
			c.baFilter[strings.ToUpper(strings.TrimSpace(ba))] = true
		}
	}
	return c
}

// Name returns the registry key, "eia.860m".
func (c *Crawler) Name() string { return Source }

// Seeds returns the single discovery job that starts a full crawl.
func (c *Crawler) Seeds() []core.Job {
	return []core.Job{c.job(core.KindDiscover, nil, 0)}
}

// URLFor returns the workbook URL for a release.
func (c *Crawler) URLFor(r Release) string {
	return c.baseURL + "/" + r.FileName()
}

// Dataset returns the record dataset name for a sheet, e.g. "generators_planned".
func Dataset(sheet string) string {
	s := strings.ToLower(strings.TrimSpace(sheet))
	s = strings.ReplaceAll(s, " ", "_")
	return "generators_" + s
}

// Handle executes one job. It dispatches on job.Kind and is idempotent: a
// repeated fetch of an unchanged workbook reports NotModified without
// re-storing it, and a repeated parse produces identical RecordIDs.
func (c *Crawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(ctx, job, deps)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("eia: unsupported job kind %q", job.Kind)
	}
}

// discover finds the current release and enqueues a fetch for it.
//
// It probes candidate months newest-first with a HEAD request, because the file
// name encodes the report month and EIA publishes with a variable lag: there is
// no fixed "latest" URL. The first candidate that answers with a workbook wins;
// superseded months answer with a redirect to an HTML index and are skipped.
func (c *Crawler) discover(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	if forced := job.Params[ParamRelease]; forced != "" {
		rel, err := ParseRelease(forced)
		if err != nil {
			return core.Result{}, err
		}
		return core.Result{
			NextJobs: []core.Job{c.fetchJob(rel, job)},
			Notes:    fmt.Sprintf("release %s forced by job params", rel),
		}, nil
	}

	now := deps.Clock.Now()
	var (
		probed []string
		found  []core.Job
	)
	for i := range c.lookback {
		rel := ReleaseFromTime(now).AddMonths(-i)
		u := c.URLFor(rel)
		ok, why := c.probe(ctx, u, deps)
		probed = append(probed, fmt.Sprintf("%s=%s", rel, why))
		if !ok {
			continue
		}
		found = append(found, c.fetchJob(rel, job))
		break
	}
	if len(found) == 0 {
		return core.Result{Notes: "no release found; probed " + strings.Join(probed, " ")},
			fmt.Errorf("eia: no EIA-860M workbook found in the last %d months (probed %s)",
				c.lookback, strings.Join(probed, " "))
	}
	return core.Result{NextJobs: found, Notes: "probed " + strings.Join(probed, " ")}, nil
}

// probe reports whether u currently serves a workbook. It uses HEAD so that
// discovery never downloads the ~14 MB file just to learn it exists.
func (c *Crawler) probe(ctx context.Context, u string, deps core.Deps) (bool, string) {
	resp, err := deps.HTTP.Do(ctx, core.Request{Method: "HEAD", URL: u})
	if err != nil {
		return false, "error"
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Sprintf("http%d", resp.StatusCode)
	}
	if !looksLikeWorkbookURL(resp.FinalURL) || !workbookContentType(resp.Headers) {
		return false, "not-xlsx"
	}
	return true, "ok"
}

// fetch downloads one workbook and stores it verbatim.
func (c *Crawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	rel, err := ParseRelease(job.Params[ParamRelease])
	if err != nil {
		return core.Result{}, err
	}
	u := job.Params[ParamURL]
	if u == "" {
		u = c.URLFor(rel)
	}
	resp, err := deps.HTTP.Do(ctx, core.Request{
		URL:            u,
		ConditionalKey: Source + ":" + rel.ReportMonth(),
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("eia: fetching %s: %w", rel, err)
	}

	// A redirect off the .xlsx path means this month is superseded. Storing the
	// HTML index would produce an artifact that fails in a parse job for a
	// reason that looks like a parser bug.
	if !looksLikeWorkbookURL(resp.FinalURL) || !isZip(resp.Body) {
		return core.Result{}, fmt.Errorf("%w: %s served %s (%d bytes, content-type %q)",
			ErrNotAWorkbook, u, resp.FinalURL, len(resp.Body), header(resp.Headers, "Content-Type"))
	}

	key := artifactKey(rel, resp.Body)
	force := job.Params[ParamForce] == "true"
	if !force {
		exists, err := deps.Store.Exists(ctx, key)
		if err != nil {
			return core.Result{}, fmt.Errorf("eia: checking %s: %w", key, err)
		}
		if exists {
			return core.Result{
				ArtifactKeys: []string{key},
				NotModified:  true,
				NextJobs:     c.parseJobs(rel, key, u, resp.FetchedAt, job),
				Notes:        "artifact already stored; re-parsing is idempotent",
			}, nil
		}
	}

	meta := map[string]string{
		"source":     Source,
		"release":    rel.ReportMonth(),
		"source_url": u,
		"fetched_at": resp.FetchedAt.UTC().Format(time.RFC3339),
		"sha256":     records.HashBytes(resp.Body),
	}
	if err := deps.Store.Put(ctx, key, bytes.NewReader(resp.Body), meta); err != nil {
		return core.Result{}, fmt.Errorf("eia: storing %s: %w", key, err)
	}
	return core.Result{
		ArtifactKeys: []string{key},
		NotModified:  resp.NotModified,
		NextJobs:     c.parseJobs(rel, key, u, resp.FetchedAt, job),
		Notes:        fmt.Sprintf("stored %d bytes for release %s", len(resp.Body), rel),
	}, nil
}

// parse turns a stored workbook into records for one sheet.
func (c *Crawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	rel, err := ParseRelease(job.Params[ParamRelease])
	if err != nil {
		return core.Result{}, err
	}
	key := job.Params[ParamArtifact]
	if key == "" {
		return core.Result{}, errors.New("eia: parse job has no " + ParamArtifact + " param")
	}
	sheet := job.Params[ParamSheet]
	if sheet == "" {
		sheet = SheetPlanned
	}

	rc, err := deps.Store.Get(ctx, key)
	if err != nil {
		return core.Result{}, fmt.Errorf("eia: reading artifact %s: %w", key, err)
	}
	defer rc.Close() //nolint:errcheck // read-only

	body, err := io.ReadAll(rc)
	if err != nil {
		return core.Result{}, fmt.Errorf("eia: reading artifact %s: %w", key, err)
	}

	srcURL, fetchedAt := c.provenance(ctx, job, key, deps)
	return c.ParseWorkbook(ctx, ParseInput{
		Body:        body,
		Release:     rel,
		Sheet:       sheet,
		SourceURL:   srcURL,
		ArtifactKey: key,
		FetchedAt:   fetchedAt,
	}, deps)
}

// ParseInput describes one parse of one sheet of one release. It is exported so
// the parse path can be exercised — and replayed — without a job, a queue or a
// network, which is what makes a parser fix testable against captured bytes.
type ParseInput struct {
	// Body is the raw workbook.
	Body []byte
	// Release is the report month the workbook belongs to.
	Release Release
	// Sheet is the inventory sheet to read. Empty means [SheetPlanned].
	Sheet string
	// SourceURL and FetchedAt are the provenance every record must carry.
	SourceURL string
	FetchedAt time.Time
	// ArtifactKey is the stored raw object these records came from.
	ArtifactKey string
}

// ParseWorkbook parses one sheet and writes record batches through deps.Store.
//
// The header row is located by scanning for the "Balancing Authority Code"
// marker rather than hardcoded to row 3: rows 1 and 2 of every sheet are a
// title and a blank, and EIA has moved that block before. Rows are emitted in
// sheet order, so re-parsing the same bytes produces byte-identical batches.
func (c *Crawler) ParseWorkbook(ctx context.Context, in ParseInput, deps core.Deps) (core.Result, error) {
	sheet := in.Sheet
	if sheet == "" {
		sheet = SheetPlanned
	}
	if !in.Release.Valid() {
		return core.Result{}, fmt.Errorf("eia: invalid release %v", in.Release)
	}

	wb, err := xlsx.OpenReader(bytes.NewReader(in.Body))
	if err != nil {
		return core.Result{}, fmt.Errorf("eia: opening workbook: %w", err)
	}
	defer wb.Close() //nolint:errcheck // read-only

	resolved, ok := wb.FindSheet(sheet)
	if !ok {
		return core.Result{}, fmt.Errorf("eia: sheet %q not found in release %s", sheet, in.Release)
	}

	headerRow, err := wb.FindHeaderRow(resolved, colBACode)
	if err != nil {
		return core.Result{}, fmt.Errorf("eia: locating header row on %q: %w", resolved, err)
	}

	it, err := wb.Rows(resolved,
		xlsx.WithHeaderRow(headerRow),
		xlsx.RequireColumn(colPlantID),
		xlsx.RequireColumn(colGeneratorID),
	)
	if err != nil {
		return core.Result{}, fmt.Errorf("eia: iterating %q: %w", resolved, err)
	}
	defer it.Close() //nolint:errcheck // read-only

	dataset := Dataset(resolved)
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
		// Partition is the fetch date, so a backfill that parses many releases
		// on one day puts them all in one partition; the artifact key is what
		// keeps each release's parts distinct.
		Discriminator: records.DiscriminatorFromKey(in.ArtifactKey),
		Meta: map[string]string{
			"release":      in.Release.ReportMonth(),
			"sheet":        resolved,
			"artifact_key": in.ArtifactKey,
		},
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("eia: creating batch writer: %w", err)
	}
	defer w.Close(ctx) //nolint:errcheck // Close is idempotent; the success path checks the error

	// observedAt is the first day of the report month: EIA's own notion of when
	// the fact was true, which is what stage-change detection must key off.
	observedAt := time.Date(in.Release.Year, in.Release.Month, 1, 0, 0, 0, 0, time.UTC)

	var (
		seen, kept, warnCount int
		logged                int
	)
	for it.Next() {
		seen++
		row := it.Row()
		if !c.keepBA(row.Get(colBACode)) {
			continue
		}
		g, warns := generatorFrom(row, in.Release, resolved)
		warnCount += len(warns)
		for _, wn := range warns {
			if logged < c.maxWarns {
				logged++
				deps.Log.Warn("eia: unconvertible cell",
					"sheet", resolved, "row", wn.Row, "column", wn.Column,
					"value", wn.Value, "err", wn.Err)
			}
		}
		env, err := b.Envelope(g.NaturalKey(), observedAt, g)
		if err != nil {
			return core.Result{}, fmt.Errorf("eia: building envelope for row %d: %w", row.Number(), err)
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, fmt.Errorf("eia: writing record for row %d: %w", row.Number(), err)
		}
		kept++
	}
	if err := it.Err(); err != nil {
		return core.Result{}, fmt.Errorf("eia: reading %q: %w", resolved, err)
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("eia: finalising records: %w", err)
	}

	notes := fmt.Sprintf("release %s sheet %q header row %d: %d rows read, %d emitted, %d cell warnings",
		in.Release, resolved, headerRow, seen, kept, warnCount)
	if skipped := it.Skipped(); skipped > 0 {
		notes += fmt.Sprintf(", %d rows undecodable", skipped)
		deps.Log.Warn("eia: rows dropped by the workbook reader", "sheet", resolved, "count", skipped)
	}
	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		Notes:       notes,
	}, nil
}

// keepBA applies the balancing-authority filter.
func (c *Crawler) keepBA(code string) bool {
	if c.baFilter == nil {
		return true
	}
	return c.baFilter[strings.ToUpper(strings.TrimSpace(code))]
}

// provenance recovers the source URL and fetch time for a parse job, preferring
// the job params and falling back to the metadata stored beside the artifact.
// One of the two must yield a fetch time or record validation will reject every
// envelope, so a missing value is filled from the clock and logged rather than
// producing an opaque validation failure per row.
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
		deps.Log.Warn("eia: no fetch time on job or artifact metadata; using the clock",
			"artifact", key)
	}
	return srcURL, fetchedAt
}

// fetchJob builds the fetch job for a release, inheriting the force flag.
func (c *Crawler) fetchJob(rel Release, parent core.Job) core.Job {
	p := map[string]string{
		ParamRelease: rel.ReportMonth(),
		ParamURL:     c.URLFor(rel),
	}
	if parent.Params[ParamForce] == "true" {
		p[ParamForce] = "true"
	}
	return c.job(core.KindFetch, p, parent.Priority)
}

// parseJobs builds one parse job per configured sheet.
func (c *Crawler) parseJobs(rel Release, key, u string, fetchedAt time.Time, parent core.Job) []core.Job {
	jobs := make([]core.Job, 0, len(c.sheets))
	for _, sheet := range c.sheets {
		jobs = append(jobs, c.job(core.KindParse, map[string]string{
			ParamRelease:   rel.ReportMonth(),
			ParamArtifact:  key,
			ParamURL:       u,
			ParamSheet:     sheet,
			ParamFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
		}, parent.Priority))
	}
	return jobs
}

// job builds a job with a deterministic ID derived from its source, kind and
// params, so that re-enqueueing identical work is detectable.
func (c *Crawler) job(kind core.JobKind, params map[string]string, priority int) core.Job {
	return core.Job{
		ID:       JobID(kind, params),
		Source:   Source,
		Kind:     kind,
		Params:   params,
		Priority: priority,
	}
}

// JobID returns the deterministic identifier for an EIA job. Equal params in any
// map iteration order produce the same ID.
func JobID(kind core.JobKind, params map[string]string) string {
	parts := make([]string, 0, len(params)*2)
	for _, k := range slices.Sorted(maps.Keys(params)) {
		parts = append(parts, k, params[k])
	}
	return records.RecordID(Source, string(kind), parts...)
}

// artifactKey returns the content-addressed key for a stored workbook, matching
// the raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/{sha256[:12]}-{filename} layout in
// docs/ARCHITECTURE.md. The date path segments are the report month rather than
// the fetch date so that re-fetching the same release lands on the same key.
func artifactKey(rel Release, body []byte) string {
	sum := records.HashBytes(body)
	return fmt.Sprintf("raw/eia/860m/%04d/%02d/01/%s-%s",
		rel.Year, int(rel.Month), sum[:12], rel.FileName())
}

// isZip reports whether b begins with a ZIP local-file-header signature, which
// every .xlsx does. Checking the bytes rather than the Content-Type header is
// what catches an origin that serves an HTML error page with a spreadsheet MIME
// type — which is exactly what a CDN does for a superseded month.
func isZip(b []byte) bool {
	return len(b) >= 4 && b[0] == 'P' && b[1] == 'K' &&
		(b[2] == 3 || b[2] == 5 || b[2] == 7) &&
		(b[3] == 4 || b[3] == 6 || b[3] == 8)
}

// looksLikeWorkbookURL reports whether u still points at an .xlsx after
// redirects. An empty URL is treated as "unchanged" because a HEAD response
// with no FinalURL has not redirected anywhere.
func looksLikeWorkbookURL(u string) bool {
	if u == "" {
		return true
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return false
	}
	return strings.HasSuffix(strings.ToLower(parsed.Path), ".xlsx")
}

// workbookContentType reports whether the headers describe a spreadsheet. It is
// lenient: some EIA responses omit the header entirely, and the byte check in
// fetch is the authoritative test.
func workbookContentType(h map[string]string) bool {
	ct := strings.ToLower(header(h, "Content-Type"))
	if ct == "" {
		return true
	}
	return strings.Contains(ct, "spreadsheet") ||
		strings.Contains(ct, "excel") ||
		strings.Contains(ct, "octet-stream")
}

// header reads a header case-insensitively. core.Response.Headers is documented
// as canonical MIME form, but a test double or a future adapter may not be.
func header(h map[string]string, name string) string {
	if v, ok := h[name]; ok {
		return v
	}
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}
