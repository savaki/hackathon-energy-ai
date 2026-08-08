package txcomptroller

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/delimited"
	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// Job parameter keys.
const (
	// ParamTable names the table a job operates on.
	ParamTable = "table"
	// ParamURL is the absolute URL fetched.
	ParamURL = "url"
	// ParamArtifact is the object-store key of the stored raw bytes.
	ParamArtifact = "artifact"
	// ParamFormat is "csv" or "json", so a parse job knows how to decode.
	ParamFormat = "format"
	// ParamFetchedAt is the RFC3339 fetch time.
	ParamFetchedAt = "fetched_at"
	// ParamForce disables the not-modified short circuit when "true".
	ParamForce = "force"
)

// Transport formats a fetch can produce.
const (
	FormatCSV  = "csv"
	FormatJSON = "json"
)

// Config configures a [Crawler]. The zero value is the verified production
// configuration.
type Config struct {
	// APIBase overrides [DefaultAPIBase].
	APIBase string
	// CSVBase overrides [DefaultCSVBase].
	CSVBase string
	// Tables restricts the crawl. Empty means every table in [TableOrder].
	Tables []TableName
	// PreferAPI forces the API path even for tables that have a CSV mirror.
	// The mirror is the default because it is one conditional request for the
	// whole table; the API is there for tables without one, and for a targeted
	// re-pull.
	PreferAPI bool
	// PageLimit overrides [APIPageLimit].
	PageLimit int
}

// Crawler implements core.Crawler for the Texas Comptroller. It is stateless
// and safe for concurrent use.
type Crawler struct {
	apiBase   string
	csvBase   string
	tables    []Table
	preferAPI bool
	pageLimit int
}

var _ core.Crawler = (*Crawler)(nil)

// New returns a crawler configured by cfg, falling back to the documented
// defaults for absent or invalid values.
func New(cfg Config) *Crawler {
	c := &Crawler{
		apiBase:   strings.TrimSuffix(cfg.APIBase, "/"),
		csvBase:   strings.TrimSuffix(cfg.CSVBase, "/"),
		preferAPI: cfg.PreferAPI,
		pageLimit: cfg.PageLimit,
	}
	if c.apiBase == "" {
		c.apiBase = DefaultAPIBase
	}
	if c.csvBase == "" {
		c.csvBase = DefaultCSVBase
	}
	if c.pageLimit <= 0 {
		c.pageLimit = APIPageLimit
	}
	names := cfg.Tables
	if len(names) == 0 {
		names = TableOrder
	}
	for _, n := range names {
		if t, ok := Lookup(n); ok {
			c.tables = append(c.tables, t)
		}
	}
	return c
}

// Name returns the registry key, "txcomptroller".
func (c *Crawler) Name() string { return Source }

// Seeds returns the single discovery job that starts a full crawl.
func (c *Crawler) Seeds() []core.Job {
	return []core.Job{c.job(core.KindDiscover, nil, 0)}
}

// Handle executes one job.
func (c *Crawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(ctx, job, deps)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("txcomptroller: unsupported job kind %q", job.Kind)
	}
}

// discover fans out one fetch job per configured table.
//
// Priority is set from [Table.EarlySignal] so that a reinvestment zone — the
// earliest signal in the system — is fetched before a Chapter 312 abatement
// whose median filing lag is four years.
func (c *Crawler) discover(_ context.Context, job core.Job, _ core.Deps) (core.Result, error) {
	only := TableName(job.Params[ParamTable])
	jobs := make([]core.Job, 0, len(c.tables))
	for _, t := range c.tables {
		if only != "" && t.Name != only {
			continue
		}
		u, format := c.fetchTarget(t)
		params := map[string]string{
			ParamTable:  string(t.Name),
			ParamURL:    u,
			ParamFormat: format,
		}
		if job.Params[ParamForce] == "true" {
			params[ParamForce] = "true"
		}
		priority := 0
		if t.EarlySignal {
			priority = 10
		}
		jobs = append(jobs, c.job(core.KindFetch, params, priority))
	}
	if len(jobs) == 0 {
		return core.Result{}, fmt.Errorf("txcomptroller: no tables selected (filter %q)", only)
	}
	return core.Result{
		NextJobs: jobs,
		Notes:    fmt.Sprintf("enqueued %d table fetches", len(jobs)),
	}, nil
}

// fetchTarget picks the transport for a table.
//
// The CSV mirror wins whenever there is one: it is a single request for the
// whole table, it carries ETag and Last-Modified so an unchanged table costs a
// 304, and for the reinvestment zones the "-detail" export carries five columns
// the API projection does not. JETI has no working mirror and falls back to the
// API automatically rather than failing.
func (c *Crawler) fetchTarget(t Table) (string, string) {
	if !c.preferAPI {
		if u := t.PreferredCSVURL(c.csvBase); u != "" {
			return u, FormatCSV
		}
	}
	return Query{Table: t, Length: c.pageLimit}.URL(c.apiBase), FormatJSON
}

// fetch retrieves one table and stores the bytes verbatim.
func (c *Crawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	t, err := c.table(job)
	if err != nil {
		return core.Result{}, err
	}
	u := job.Params[ParamURL]
	format := job.Params[ParamFormat]
	if u == "" {
		u, format = c.fetchTarget(t)
	}
	if format == "" {
		format = FormatCSV
	}

	// A JSON target is always a paged pull: one request returns one page, and a
	// table larger than the page size would otherwise be silently truncated to
	// its first page.
	if format == FormatJSON {
		return c.fetchViaAPI(ctx, t, job, deps)
	}

	resp, err := deps.HTTP.Do(ctx, core.Request{
		URL:            u,
		ConditionalKey: Source + ":" + string(t.Name) + ":" + format,
	})
	// A table whose CSV mirror has been withdrawn must fall back to the API
	// rather than losing the table. JETI's already answers AccessDenied.
	switch {
	case err != nil:
		deps.Log.Warn("txcomptroller: CSV mirror unavailable, falling back to the API",
			"table", t.Name, "url", u, "err", err)
		return c.fetchViaAPI(ctx, t, job, deps)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		deps.Log.Warn("txcomptroller: CSV mirror returned an error status, falling back to the API",
			"table", t.Name, "url", u, "status", resp.StatusCode)
		return c.fetchViaAPI(ctx, t, job, deps)
	case !resp.NotModified && !looksLikeCSV(resp.Body):
		deps.Log.Warn("txcomptroller: CSV mirror did not return CSV, falling back to the API",
			"table", t.Name, "url", u, "bytes", len(resp.Body))
		return c.fetchViaAPI(ctx, t, job, deps)
	}

	return c.store(ctx, t, u, format, resp, job, deps)
}

// fetchViaAPI pulls a whole table through the JSON API, paging until the
// reported total is reached.
func (c *Crawler) fetchViaAPI(ctx context.Context, t Table, job core.Job, deps core.Deps) (core.Result, error) {
	var (
		rows      []map[string]any
		total     int
		lastResp  *core.Response
		firstURL  string
		lastUpd   string
		altFields map[string]string
	)
	for page := range APIMaxPages {
		q := Query{Table: t, Start: len(rows), Length: c.pageLimit, Draw: page + 1}
		u := q.URL(c.apiBase)
		if firstURL == "" {
			firstURL = u
		}
		resp, err := deps.HTTP.Do(ctx, core.Request{URL: u})
		if err != nil {
			return core.Result{}, fmt.Errorf("txcomptroller: API page %d for %s: %w", page, t.Name, err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return core.Result{}, fmt.Errorf("txcomptroller: API page %d for %s: status %d",
				page, t.Name, resp.StatusCode)
		}
		var decoded APIResponse
		if err := json.Unmarshal(resp.Body, &decoded); err != nil {
			return core.Result{}, fmt.Errorf("txcomptroller: decoding API page %d for %s: %w", page, t.Name, err)
		}
		if err := decoded.Validate(); err != nil {
			return core.Result{}, fmt.Errorf("txcomptroller: %s: %w", t.Name, err)
		}
		lastResp = resp
		if len(decoded.Data) == 0 {
			break
		}
		rows = append(rows, decoded.Data...)
		total = decoded.RecordsTotal
		lastUpd = decoded.LastUpdated
		if decoded.AltFieldNames != nil {
			altFields = decoded.AltFieldNames
		}

		// Stop on a short page. It is the only condition that is correct for
		// both an unfiltered pull, where recordsTotal is the target, and a
		// filtered one, where recordsFiltered is smaller than recordsTotal and
		// comparing against the latter would page forever.
		if len(decoded.Data) < c.pageLimit {
			break
		}
		if decoded.RecordsFiltered > 0 && len(rows) >= decoded.RecordsFiltered {
			break
		}
		if total > 0 && len(rows) >= total {
			break
		}
		if page == APIMaxPages-1 {
			return core.Result{}, fmt.Errorf("%w: %s stopped at %d of %d rows after %d pages",
				ErrNoProgress, t.Name, len(rows), total, APIMaxPages)
		}
	}
	if lastResp == nil {
		return core.Result{}, fmt.Errorf("txcomptroller: no API response for %s", t.Name)
	}
	if total > 0 && len(rows) < total {
		deps.Log.Warn("txcomptroller: API pull is short of the reported total",
			"table", t.Name, "got", len(rows), "total", total)
	}

	// Re-materialise the paged pull as one envelope so the stored artifact is a
	// complete, self-describing capture rather than N page objects a parser
	// would have to reassemble.
	merged := APIResponse{
		Draw: 1, RecordsTotal: total, RecordsFiltered: total,
		Data: rows, Success: true, LastUpdated: lastUpd, AltFieldNames: altFields,
	}
	body, err := json.Marshal(merged)
	if err != nil {
		return core.Result{}, fmt.Errorf("txcomptroller: re-encoding %s: %w", t.Name, err)
	}
	synth := &core.Response{
		StatusCode: 200,
		Body:       body,
		FinalURL:   firstURL,
		FetchedAt:  lastResp.FetchedAt,
		Headers:    map[string]string{"Content-Type": "application/json"},
	}
	return c.store(ctx, t, firstURL, FormatJSON, synth, job, deps)
}

// store writes the raw bytes and enqueues the parse job.
func (c *Crawler) store(ctx context.Context, t Table, u, format string,
	resp *core.Response, job core.Job, deps core.Deps) (core.Result, error) {

	fetchedAt := resp.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = deps.Clock.Now()
	}
	key := artifactKey(t, format, fetchedAt, resp.Body)

	if job.Params[ParamForce] != "true" {
		exists, err := deps.Store.Exists(ctx, key)
		if err != nil {
			return core.Result{}, fmt.Errorf("txcomptroller: checking %s: %w", key, err)
		}
		if exists {
			return core.Result{
				ArtifactKeys: []string{key},
				NotModified:  true,
				NextJobs:     []core.Job{c.parseJob(t, key, u, format, fetchedAt, job)},
				Notes:        "artifact already stored; re-parsing is idempotent",
			}, nil
		}
	}
	meta := map[string]string{
		"source":     Source,
		"table":      string(t.Name),
		"format":     format,
		"source_url": u,
		"fetched_at": fetchedAt.UTC().Format(time.RFC3339),
		"sha256":     records.HashBytes(resp.Body),
	}
	if err := deps.Store.Put(ctx, key, bytes.NewReader(resp.Body), meta); err != nil {
		return core.Result{}, fmt.Errorf("txcomptroller: storing %s: %w", key, err)
	}
	return core.Result{
		ArtifactKeys: []string{key},
		NotModified:  resp.NotModified,
		NextJobs:     []core.Job{c.parseJob(t, key, u, format, fetchedAt, job)},
		Notes:        fmt.Sprintf("stored %d bytes of %s for %s", len(resp.Body), format, t.Name),
	}, nil
}

// parse turns a stored artifact into records and advances the table's cursor.
func (c *Crawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	t, err := c.table(job)
	if err != nil {
		return core.Result{}, err
	}
	key := job.Params[ParamArtifact]
	if key == "" {
		return core.Result{}, fmt.Errorf("txcomptroller: parse job has no %s param", ParamArtifact)
	}
	rc, err := deps.Store.Get(ctx, key)
	if err != nil {
		return core.Result{}, fmt.Errorf("txcomptroller: reading artifact %s: %w", key, err)
	}
	defer rc.Close() //nolint:errcheck // read-only
	body, err := io.ReadAll(rc)
	if err != nil {
		return core.Result{}, fmt.Errorf("txcomptroller: reading artifact %s: %w", key, err)
	}

	srcURL, fetchedAt, format := c.provenance(ctx, job, key, deps)
	return c.ParseBytes(ctx, ParseInput{
		Body:        body,
		Table:       t,
		Format:      format,
		SourceURL:   srcURL,
		ArtifactKey: key,
		FetchedAt:   fetchedAt,
	}, deps)
}

// ParseInput describes one parse of one stored artifact. It is exported so the
// parse path can be replayed against captured bytes with no network and no
// queue, which is what makes a parser fix cheap.
type ParseInput struct {
	Body        []byte
	Table       Table
	Format      string // FormatCSV or FormatJSON; empty means CSV
	SourceURL   string
	ArtifactKey string
	FetchedAt   time.Time
	// SkipCheckpoint suppresses the state-store write. Set it when replaying
	// history, so a backfill cannot advance the live cursor past rows the
	// incremental crawl has not seen.
	SkipCheckpoint bool
}

// ParseBytes decodes an artifact, emits one record per row and advances the
// table's checkpoint.
//
// Rows are emitted in file order, so a re-parse of unchanged bytes produces
// byte-identical batches. Every row is emitted regardless of the checkpoint:
// the cursor bounds what is fetched, not what is written, and a re-emitted row
// upserts by RecordID.
func (c *Crawler) ParseBytes(ctx context.Context, in ParseInput, deps core.Deps) (core.Result, error) {
	t := in.Table
	if t.Name == "" {
		return core.Result{}, fmt.Errorf("txcomptroller: parse input has no table")
	}
	rows, header, err := decodeRows(in.Body, in.Format, t, deps)
	if err != nil {
		return core.Result{}, err
	}

	state, prev, err := c.loadCheckpoint(ctx, t, deps)
	if err != nil {
		return core.Result{}, err
	}
	cb := NewCheckpointBuilder(t, prev)

	b := records.Builder{
		Source:        Source,
		Dataset:       t.Dataset,
		SourceURL:     in.SourceURL,
		ArtifactKey:   in.ArtifactKey,
		FetchedAt:     in.FetchedAt,
		SchemaVersion: SchemaVersion,
	}
	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source:    Source,
		Dataset:   t.Dataset,
		Partition: in.FetchedAt,
		// Each table has its own dataset today, so this is defence against a
		// second fetch of one table in a day and against two tables ever
		// sharing a dataset.
		Discriminator: records.DiscriminatorFromKey(in.ArtifactKey),
		Meta: map[string]string{
			"table":        string(t.Name),
			"artifact_key": in.ArtifactKey,
			"format":       in.Format,
		},
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("txcomptroller: creating batch writer: %w", err)
	}
	defer w.Close(ctx) //nolint:errcheck // idempotent; the success path checks the error

	seenKeys := make(map[string]bool, len(rows))
	var duplicates int
	for i, row := range rows {
		cb.Observe(row)
		if err := cb.Err(); err != nil {
			return core.Result{}, err
		}
		rec := buildRecord(t, row, header, i)
		key := strings.Join(rec.NaturalKey, "\x1f")
		if seenKeys[key] {
			duplicates++
			deps.Log.Warn("txcomptroller: duplicate natural key in one export",
				"table", t.Name, "key", key, "row", i+1)
			continue
		}
		seenKeys[key] = true

		env, err := b.Envelope(rec.NaturalKey, rec.ObservedAt, rec)
		if err != nil {
			return core.Result{}, fmt.Errorf("txcomptroller: building envelope for row %d: %w", i+1, err)
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, fmt.Errorf("txcomptroller: writing row %d: %w", i+1, err)
		}
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("txcomptroller: finalising records: %w", err)
	}

	cp, err := cb.Checkpoint(deps.Clock.Now())
	if err != nil {
		return core.Result{}, err
	}
	if !in.SkipCheckpoint && deps.State != nil {
		state.Set(cp)
		encoded, err := state.Encode()
		if err != nil {
			return core.Result{}, err
		}
		if err := deps.State.PutCheckpoint(ctx, Source, encoded); err != nil {
			return core.Result{}, fmt.Errorf("txcomptroller: saving checkpoint: %w", err)
		}
	}

	notes := fmt.Sprintf("table %s: %d rows, %d new or changed, cursor %s=%s seq=%s",
		t.Name, cb.Rows(), cb.NewOrChanged(), cp.ChangeColumn,
		cp.LastChange.Format(time.RFC3339), cp.MaxSequence)
	if duplicates > 0 {
		notes += fmt.Sprintf(", %d duplicate keys dropped", duplicates)
	}
	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		Notes:       notes,
	}, nil
}

// decodeRows turns raw bytes into string-keyed rows plus the column order.
func decodeRows(body []byte, format string, t Table, deps core.Deps) ([]map[string]string, []string, error) {
	if format == FormatJSON {
		var resp APIResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, nil, fmt.Errorf("txcomptroller: decoding %s JSON: %w", t.Name, err)
		}
		if err := resp.Validate(); err != nil {
			return nil, nil, fmt.Errorf("txcomptroller: %s: %w", t.Name, err)
		}
		return resp.Rows(), t.APIColumns, nil
	}
	r, err := delimited.NewCSVReader(bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("txcomptroller: opening %s CSV: %w", t.Name, err)
	}
	var rows []map[string]string
	for r.Next() {
		rows = append(rows, r.Record().Map())
	}
	if err := r.Err(); err != nil {
		return nil, nil, fmt.Errorf("txcomptroller: reading %s CSV: %w", t.Name, err)
	}
	if n := r.WarningCount(); n > 0 {
		deps.Log.Warn("txcomptroller: malformed CSV rows", "table", t.Name, "count", n)
	}
	return rows, r.Header(), nil
}

// loadCheckpoint reads the persisted cursor set. A missing state store is not
// an error: a one-shot replay has no cursor to keep.
func (c *Crawler) loadCheckpoint(ctx context.Context, t Table, deps core.Deps) (*CheckpointState, Checkpoint, error) {
	if deps.State == nil {
		return &CheckpointState{Version: 1, Tables: map[TableName]Checkpoint{}}, Checkpoint{Table: t.Name}, nil
	}
	raw, err := deps.State.GetCheckpoint(ctx, Source)
	if err != nil {
		return nil, Checkpoint{}, fmt.Errorf("txcomptroller: loading checkpoint: %w", err)
	}
	state, err := LoadCheckpointState(raw)
	if err != nil {
		return nil, Checkpoint{}, err
	}
	return state, state.Get(t.Name), nil
}

// provenance recovers the source URL, fetch time and format for a parse job.
func (c *Crawler) provenance(ctx context.Context, job core.Job, key string, deps core.Deps) (string, time.Time, string) {
	srcURL := job.Params[ParamURL]
	format := job.Params[ParamFormat]
	var fetchedAt time.Time
	if s := job.Params[ParamFetchedAt]; s != "" {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			fetchedAt = t
		}
	}
	if srcURL == "" || fetchedAt.IsZero() || format == "" {
		if meta, err := deps.Store.Meta(ctx, key); err == nil {
			if srcURL == "" {
				srcURL = meta["source_url"]
			}
			if format == "" {
				format = meta["format"]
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
		deps.Log.Warn("txcomptroller: no fetch time on job or artifact metadata; using the clock", "artifact", key)
	}
	if format == "" {
		format = FormatCSV
	}
	return srcURL, fetchedAt, format
}

// table resolves the table named in a job.
func (c *Crawler) table(job core.Job) (Table, error) {
	name := TableName(job.Params[ParamTable])
	if name == "" {
		return Table{}, fmt.Errorf("txcomptroller: job has no %s param", ParamTable)
	}
	t, ok := Lookup(name)
	if !ok {
		return Table{}, fmt.Errorf("txcomptroller: unknown table %q", name)
	}
	return t, nil
}

func (c *Crawler) parseJob(t Table, key, u, format string, fetchedAt time.Time, parent core.Job) core.Job {
	return c.job(core.KindParse, map[string]string{
		ParamTable:     string(t.Name),
		ParamArtifact:  key,
		ParamURL:       u,
		ParamFormat:    format,
		ParamFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
	}, parent.Priority)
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

// JobID returns the deterministic identifier for a job. Equal params in any map
// iteration order produce the same ID.
func JobID(kind core.JobKind, params map[string]string) string {
	parts := make([]string, 0, len(params)*2)
	for _, k := range slices.Sorted(maps.Keys(params)) {
		parts = append(parts, k, params[k])
	}
	return records.RecordID(Source, string(kind), parts...)
}

// artifactKey follows the raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/{hash}-{name}
// layout from docs/ARCHITECTURE.md.
func artifactKey(t Table, format string, fetchedAt time.Time, body []byte) string {
	sum := records.HashBytes(body)
	d := fetchedAt.UTC()
	return fmt.Sprintf("raw/txcomptroller/%s/%04d/%02d/%02d/%s-%s.%s",
		t.Name, d.Year(), int(d.Month()), d.Day(), sum[:12], t.Name, format)
}

// looksLikeCSV reports whether the body plausibly starts with a CSV header
// rather than an XML or HTML error document. The mirrors are served from object
// storage, which answers a withdrawn object with an XML <Error> body and a 403 —
// storing that under a .csv key would produce a parse failure days later.
func looksLikeCSV(body []byte) bool {
	trimmed := bytes.TrimLeft(body, "\xef\xbb\xbf \t\r\n")
	if len(trimmed) == 0 {
		return false
	}
	if trimmed[0] == '<' || trimmed[0] == '{' || trimmed[0] == '[' {
		return false
	}
	// A header line must exist and contain a delimiter.
	line, _, _ := bytes.Cut(trimmed, []byte("\n"))
	return bytes.ContainsRune(line, ',')
}

// asDate parses a cell using the table's declared layout for that column,
// falling back to the shared field parser. Returns the zero time for a blank or
// unparseable value: a missing date is real data here.
func asDate(t Table, column, value string) time.Time {
	v := field.Norm(value)
	if v == "" {
		return time.Time{}
	}
	if layout, ok := t.DateLayouts[column]; ok {
		if parsed, err := time.ParseInLocation(layout, v, time.UTC); err == nil {
			return parsed
		}
	}
	parsed, err := field.Date(v)
	if err != nil {
		return time.Time{}
	}
	return parsed
}
