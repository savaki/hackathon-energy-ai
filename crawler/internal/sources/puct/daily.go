package puct

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// NameDaily is the registry key for the daily filings crawler.
const NameDaily = "puct.daily"

// DefaultInitialLookbackDays is how far back a first run reaches when no
// checkpoint exists. Seven days is a compromise: long enough to survive a
// week's outage, short enough that a cold start is one page.
const DefaultInitialLookbackDays = 7

// DefaultMaxLookbackDays bounds a resumed run. A checkpoint that has not moved
// for months would otherwise ask for a single enormous page; past this many
// days the crawler clamps and logs, and the operator can seed the rest
// deliberately.
const DefaultMaxLookbackDays = 90

// DailyConfig configures the daily filings crawler.
type DailyConfig struct {
	// BaseURL is the Interchange origin. Defaults to DefaultBaseURL.
	BaseURL string
	// UtilityType filters by utility. "E" is electric, which is what this
	// pipeline wants; empty means every type. Defaults to "E".
	UtilityType string
	// InitialLookbackDays is the window a first run covers when no checkpoint
	// exists. Defaults to DefaultInitialLookbackDays.
	InitialLookbackDays int
	// MaxLookbackDays clamps a resumed run. Defaults to
	// DefaultMaxLookbackDays.
	MaxLookbackDays int
}

func (c DailyConfig) withDefaults() DailyConfig {
	if c.BaseURL == "" {
		c.BaseURL = DefaultBaseURL
	}
	c.BaseURL = strings.TrimSuffix(c.BaseURL, "/")
	if c.UtilityType == "" {
		c.UtilityType = "E"
	}
	if c.InitialLookbackDays <= 0 {
		c.InitialLookbackDays = DefaultInitialLookbackDays
	}
	if c.MaxLookbackDays <= 0 {
		c.MaxLookbackDays = DefaultMaxLookbackDays
	}
	return c
}

// DailyFiling is one row of the daily filings feed. Field names mirror
// [DailyColumns] verbatim so a reader can line the payload up against the
// source page without a mapping table.
type DailyFiling struct {
	ControlNumber     string `json:"control_number"`
	ItemNumber        string `json:"item_number"`
	ItemType          string `json:"item_type,omitempty"`
	DateFiled         string `json:"date_filed,omitempty"`
	UtilityType       string `json:"utility_type,omitempty"`
	FilingParty       string `json:"filing_party,omitempty"`
	FilingDescription string `json:"filing_description,omitempty"`

	// DocumentsURL is the listing page for this item's attached documents.
	DocumentsURL string `json:"documents_url,omitempty"`
}

// DailyCrawler walks the PUCT daily filings feed. It implements [core.Crawler].
//
// It is checkpointed: a scheduled run queries from the last captured filing
// date rather than re-crawling, so the daily cost is one page per day elapsed.
type DailyCrawler struct {
	cfg DailyConfig
}

// NewDailyFilings returns the daily filings crawler. The zero DailyConfig is
// usable.
//
// Prefer wiring this into the registry from the CLI over an init()-time
// registration, so that the set of active sources is visible at the call site.
func NewDailyFilings(cfg DailyConfig) *DailyCrawler {
	return &DailyCrawler{cfg: cfg.withDefaults()}
}

// Name implements [core.Crawler].
func (c *DailyCrawler) Name() string { return NameDaily }

// Config returns the effective configuration, defaults applied.
func (c *DailyCrawler) Config() DailyConfig { return c.cfg }

// Seeds implements [core.Crawler]. One discover job; the date range comes from
// the checkpoint at run time, not from the seed, so a seed enqueued days ago
// still does the right thing.
func (c *DailyCrawler) Seeds() []core.Job {
	return []core.Job{newJob(NameDaily, core.KindDiscover, 10, nil)}
}

// DailyURL builds the daily filings results URL for an inclusive date range.
func (c *DailyCrawler) DailyURL(from, to time.Time) string {
	return c.cfg.BaseURL + PathDailyFilings + "?" +
		BuildDailyQuery(from, to, c.cfg.UtilityType).Encode()
}

// Handle implements [core.Crawler].
func (c *DailyCrawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(ctx, deps)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("%w: unsupported kind %q", ErrBadJob, job.Kind)
	}
}

// discover turns the checkpoint into a date range and enqueues one fetch job.
func (c *DailyCrawler) discover(ctx context.Context, deps core.Deps) (core.Result, error) {
	now := deps.Clock.Now().UTC()
	cp, err := LoadCheckpoint(ctx, deps.State, NameDaily)
	if err != nil {
		return core.Result{}, err
	}

	from := now.AddDate(0, 0, -c.cfg.InitialLookbackDays)
	resumed := false
	if d, ok := cp.Date(); ok {
		// Inclusive resume: same-day late filings would be lost otherwise.
		from = d
		resumed = true
		if oldest := now.AddDate(0, 0, -c.cfg.MaxLookbackDays); from.Before(oldest) {
			if deps.Log != nil {
				deps.Log.Warn("puct: checkpoint older than MaxLookbackDays, clamping",
					"source", NameDaily, "checkpoint", cp.LastFilingDate,
					"clamped_to", oldest.Format(CheckpointLayout))
			}
			from = oldest
		}
	}
	if from.After(now) {
		from = now
	}

	params := map[string]string{
		"from": from.Format(CheckpointLayout),
		"to":   now.Format(CheckpointLayout),
	}
	notes := fmt.Sprintf("daily range %s..%s (resumed=%t)",
		params["from"], params["to"], resumed)
	return core.Result{
		NextJobs: []core.Job{newJob(NameDaily, core.KindFetch, 10, params)},
		Notes:    notes,
	}, nil
}

// fetch captures one daily results page verbatim and enqueues its parse.
func (c *DailyCrawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	from, to, err := jobRange(job)
	if err != nil {
		return core.Result{}, err
	}
	pageURL := c.DailyURL(from, to)
	name := fmt.Sprintf("daily-%s_%s.html",
		from.Format(CheckpointLayout), to.Format(CheckpointLayout))

	resp, key, err := fetchPage(ctx, deps, DatasetDailyFiling, pageURL, name)
	if err != nil {
		return core.Result{}, err
	}
	if key == "" {
		return core.Result{NotModified: true, Notes: "daily page unchanged"}, nil
	}

	// Validate at capture time. PathDailyWrong answers 200 with the search
	// form, and a site redesign would do the same; either way "no table" must
	// be an error here rather than an empty success three steps later.
	if _, err := findResultsTable(resp.Body, resp.FinalURL, DailyColumns); err != nil {
		return core.Result{ArtifactKeys: []string{key}}, err
	}

	params := map[string]string{
		"artifact": key,
		"from":     job.Params["from"],
		"to":       job.Params["to"],
	}
	return core.Result{
		ArtifactKeys: []string{key},
		NextJobs:     []core.Job{newJob(NameDaily, core.KindParse, 10, params)},
		NotModified:  resp.NotModified,
	}, nil
}

// parse turns a stored daily page into records and advances the checkpoint.
func (c *DailyCrawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key := job.Params["artifact"]
	if key == "" {
		return core.Result{}, fmt.Errorf("%w: parse job needs an artifact param", ErrBadJob)
	}
	body, meta, err := loadArtifact(ctx, deps, key)
	if err != nil {
		return core.Result{}, err
	}
	sourceURL := metaString(meta, "source_url")
	fetchedAt := metaTime(meta, "fetched_at", deps.Clock.Now())

	filings, err := c.ParseDaily(body, sourceURL)
	if err != nil {
		return core.Result{}, err
	}

	b := records.Builder{
		Source: Source, Dataset: DatasetDailyFiling,
		SourceURL: sourceURL, ArtifactKey: key,
		FetchedAt: fetchedAt, SchemaVersion: SchemaVersion,
	}
	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source: Source, Dataset: DatasetDailyFiling, Partition: fetchedAt,
		// One parse job per day-page fetched, all landing in the fetch date's
		// partition.
		Discriminator: records.DiscriminatorFromKey(key),
	})
	if err != nil {
		return core.Result{}, err
	}
	defer func() { _ = w.Close(ctx) }()

	var maxFiled time.Time
	for _, f := range filings {
		observed, _ := field.Date(f.DateFiled)
		env, err := b.Envelope([]string{f.ControlNumber, f.ItemNumber}, observed, f)
		if err != nil {
			return core.Result{}, err
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, err
		}
		if observed.After(maxFiled) {
			maxFiled = observed
		}
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, err
	}

	// Only now, with every record durably written, is it safe to move the
	// cursor. Advancing earlier would skip a day on any failure below.
	if !maxFiled.IsZero() {
		cp := Checkpoint{
			LastFilingDate: maxFiled.Format(CheckpointLayout),
			LastRun:        deps.Clock.Now().UTC(),
		}
		if err := SaveCheckpoint(ctx, deps.State, NameDaily, cp); err != nil {
			return core.Result{}, err
		}
	}

	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		Notes:       fmt.Sprintf("%d daily filings", len(filings)),
	}, nil
}

// ParseDaily extracts the filings from a captured daily results page.
//
// It returns an error wrapping [ErrNoResultsTable] when the page has no daily
// filings table — the [PathDailyWrong] trap and a site redesign both look like
// a healthy 200 otherwise.
func (c *DailyCrawler) ParseDaily(body []byte, sourceURL string) ([]DailyFiling, error) {
	t, err := findResultsTable(body, sourceURL, DailyColumns)
	if err != nil {
		return nil, err
	}
	rows := t.RowMaps()
	out := make([]DailyFiling, 0, len(rows))
	for _, m := range rows {
		f := DailyFiling{
			ControlNumber:     field.Norm(m["Control Number"]),
			ItemNumber:        field.Norm(m["Item Number"]),
			ItemType:          field.Norm(m["Item Type"]),
			DateFiled:         field.Norm(m["Date Filed"]),
			UtilityType:       field.Norm(m["Utility Type"]),
			FilingParty:       field.Norm(m["Filing Party"]),
			FilingDescription: field.Norm(m["Filing Description"]),
		}
		// A row with no natural key cannot be upserted, so it is dropped
		// rather than written under a colliding RecordID. The pager lives inside
		// the results table and survives that check once colspan expansion has
		// copied its text into every column, so it is rejected structurally.
		if f.ControlNumber == "" || f.ItemNumber == "" || isSpannedRow(m, DailyColumns) {
			continue
		}
		f.DocumentsURL = c.cfg.BaseURL + PathDocuments + "?" + url.Values{
			"controlNumber": {f.ControlNumber},
			"itemNumber":    {f.ItemNumber},
		}.Encode()
		out = append(out, f)
	}
	if err := checkNotAllDropped(DatasetDailyFiling, sourceURL, len(rows), len(out)); err != nil {
		return nil, err
	}
	return out, nil
}

// jobRange reads the from/to params off a fetch job.
func jobRange(job core.Job) (from, to time.Time, err error) {
	fs, ts := job.Params["from"], job.Params["to"]
	if fs == "" || ts == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: fetch job needs from and to params", ErrBadJob)
	}
	if from, err = time.Parse(CheckpointLayout, fs); err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: bad from param %q: %v", ErrBadJob, fs, err)
	}
	if to, err = time.Parse(CheckpointLayout, ts); err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: bad to param %q: %v", ErrBadJob, ts, err)
	}
	return from, to, nil
}
