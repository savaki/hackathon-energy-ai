package puct

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// NameDocket is the registry key for the docket crawler.
const NameDocket = "puct.docket"

// Control numbers worth standing crawls.
const (
	// DocketInterconnectionAgreements (35077) is "INFORMATIONAL FILING OF
	// ERCOT INTERCONNECTION AGREEMENTS PURSUANT TO SUBST. R. §25.195(e)" —
	// roughly 2,545 filings and the strongest single generation signal in
	// Texas. Every transmission and distribution utility files each ERCOT
	// Standard Generation Interconnection Agreement here, and the filing
	// description names the generator entity. See [ParseSGIA].
	DocketInterconnectionAgreements = "35077"
	// DocketLargeLoadDemandManagement (58482) is the Large Load Demand
	// Management Service docket — the data-centre interconnection policy
	// proceeding.
	DocketLargeLoadDemandManagement = "58482"
	// DocketERCOTReports (55999) carries ERCOT's periodic reports to the
	// commission.
	DocketERCOTReports = "55999"
)

// DefaultDockets are the control numbers crawled when DocketConfig leaves
// ControlNumbers unset.
var DefaultDockets = []string{
	DocketInterconnectionAgreements,
	DocketLargeLoadDemandManagement,
	DocketERCOTReports,
}

// DocketPageSize is the number of rows the Interchange puts on one filings
// page. Verified live: docket 35077 returns 2000 rows on page 1 and 545 on
// page 2. A full page is the signal that another page exists.
const DocketPageSize = 2000

// MaxDocketPages bounds the pagination fan-out. The largest docket in scope is
// two pages; this is a runaway guard, not a limit anyone should reach.
const MaxDocketPages = 50

// DocketConfig configures the docket crawler.
type DocketConfig struct {
	// BaseURL is the Interchange origin. Defaults to DefaultBaseURL.
	BaseURL string
	// ControlNumbers are the dockets to crawl. Defaults to DefaultDockets.
	ControlNumbers []string
	// MaxPages bounds pagination per docket. Defaults to MaxDocketPages.
	MaxPages int
}

func (c DocketConfig) withDefaults() DocketConfig {
	if c.BaseURL == "" {
		c.BaseURL = DefaultBaseURL
	}
	c.BaseURL = strings.TrimSuffix(c.BaseURL, "/")
	if len(c.ControlNumbers) == 0 {
		c.ControlNumbers = append([]string(nil), DefaultDockets...)
	} else {
		c.ControlNumbers = append([]string(nil), c.ControlNumbers...)
	}
	if c.MaxPages <= 0 {
		c.MaxPages = MaxDocketPages
	}
	return c
}

// DocketFiling is one row of a docket search results table. The column set is
// [DocketColumns], which differs from the daily feed's: the control number is
// implied by the query and is filled in from the job rather than the row.
type DocketFiling struct {
	ControlNumber     string `json:"control_number"`
	ItemNumber        string `json:"item_number"`
	FileStamp         string `json:"file_stamp,omitempty"`
	Party             string `json:"party,omitempty"`
	ItemType          string `json:"item_type,omitempty"`
	FilingDescription string `json:"filing_description,omitempty"`

	// DocumentsURL is the listing page for this item's attached documents.
	DocumentsURL string `json:"documents_url,omitempty"`
}

// InterconnectionAgreement is the record emitted for a docket filing whose
// description parses as an interconnection agreement. It carries the filing it
// came from so a claim about a generator can be traced to a row without a
// join.
type InterconnectionAgreement struct {
	// Filing is the docket row this was parsed from.
	Filing DocketFiling `json:"filing"`
	// Agreement is the structured reading of Filing.FilingDescription.
	Agreement Agreement `json:"agreement"`
}

// DocketCrawler walks specific PUCT control numbers. It implements
// [core.Crawler].
//
// Note on scope: this crawler does NOT detect generation Certificates of
// Convenience and Necessity, and must not be extended to. Competitive ERCOT
// generation files no CCN at all — CCN proceedings are transmission-line and
// service-territory matters only, so a "generation CCN" signal would be
// uniformly false. CCN_REG_NUM appears in [BuildFilingsQuery] solely because
// the search form requires the field to be present.
type DocketCrawler struct {
	cfg DocketConfig
}

// NewDocket returns the docket crawler. The zero DocketConfig is usable and
// crawls [DefaultDockets].
func NewDocket(cfg DocketConfig) *DocketCrawler {
	return &DocketCrawler{cfg: cfg.withDefaults()}
}

// Name implements [core.Crawler].
func (c *DocketCrawler) Name() string { return NameDocket }

// Config returns the effective configuration, defaults applied.
func (c *DocketCrawler) Config() DocketConfig { return c.cfg }

// Seeds implements [core.Crawler]: one discover job per configured docket.
func (c *DocketCrawler) Seeds() []core.Job {
	return []core.Job{newJob(NameDocket, core.KindDiscover, 5, nil)}
}

// FilingsURL builds the results URL for one docket page. page is 1-based.
func (c *DocketCrawler) FilingsURL(controlNumber string, page int) string {
	return c.cfg.BaseURL + PathFilings + "?" + BuildFilingsQuery(controlNumber, page).Encode()
}

// SearchRedirectURL builds the URL of the form's action endpoint. It always
// answers 302 to [PathFilings]; it exists so a caller can let the server
// normalise a hand-built query rather than guessing the canonical form.
func (c *DocketCrawler) SearchRedirectURL(controlNumber string, page int) string {
	return c.cfg.BaseURL + PathSearchRedirect + "?" + BuildFilingsQuery(controlNumber, page).Encode()
}

// Handle implements [core.Crawler].
func (c *DocketCrawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover()
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("%w: unsupported kind %q", ErrBadJob, job.Kind)
	}
}

// discover fans out to page 1 of every configured docket.
func (c *DocketCrawler) discover() (core.Result, error) {
	jobs := make([]core.Job, 0, len(c.cfg.ControlNumbers))
	for _, cn := range c.cfg.ControlNumbers {
		jobs = append(jobs, newJob(NameDocket, core.KindFetch, 5, map[string]string{
			"control_number": cn,
			"page":           "1",
		}))
	}
	return core.Result{
		NextJobs: jobs,
		Notes:    fmt.Sprintf("%d dockets", len(jobs)),
	}, nil
}

// fetch captures one docket page verbatim, enqueues its parse, and fans out
// further page fetches.
//
// Pagination is resolved here rather than at parse time so that a parser bug
// cannot stall page discovery: the pages are captured either way and a fixed
// parser replays against bytes already held.
func (c *DocketCrawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	cn := job.Params["control_number"]
	if cn == "" {
		return core.Result{}, fmt.Errorf("%w: fetch job needs a control_number param", ErrBadJob)
	}
	page := 1
	if p := job.Params["page"]; p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 {
			return core.Result{}, fmt.Errorf("%w: bad page param %q", ErrBadJob, p)
		}
		page = n
	}

	pageURL := c.FilingsURL(cn, page)
	resp, key, err := fetchPage(ctx, deps, DatasetDocketFiling, pageURL,
		fmt.Sprintf("docket-%s-p%d.html", cn, page))
	if err != nil {
		return core.Result{}, err
	}
	if key == "" {
		return core.Result{NotModified: true, Notes: "docket page unchanged"}, nil
	}

	t, err := findResultsTable(resp.Body, resp.FinalURL, DocketColumns)
	if err != nil {
		return core.Result{ArtifactKeys: []string{key}}, err
	}

	next := []core.Job{newJob(NameDocket, core.KindParse, 5, map[string]string{
		"artifact":       key,
		"control_number": cn,
		"page":           strconv.Itoa(page),
	})}

	// Only page 1 fans out, so a 40-page docket produces one fan-out rather
	// than a chain of 40 sequential hops.
	if page == 1 {
		for _, p := range c.nextPages(resp.Body, len(t.Rows)) {
			next = append(next, newJob(NameDocket, core.KindFetch, 5, map[string]string{
				"control_number": cn,
				"page":           strconv.Itoa(p),
			}))
		}
	}

	return core.Result{
		ArtifactKeys: []string{key},
		NextJobs:     next,
		NotModified:  resp.NotModified,
		Notes:        fmt.Sprintf("docket %s page %d: %d rows", cn, page, len(t.Rows)),
	}, nil
}

// nextPages decides which further pages to fetch.
//
// Two signals, because neither alone is reliable: the pager's own links are
// authoritative when present, but the Interchange renders only a window of
// them on very long dockets, so a page filled to exactly [DocketPageSize] is
// also treated as evidence that page 2 exists.
func (c *DocketCrawler) nextPages(body []byte, rows int) []int {
	seen := map[int]bool{1: true}
	var out []int
	for _, p := range pageLinks(body) {
		if p <= 1 || p > c.cfg.MaxPages || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	if len(out) == 0 && rows >= DocketPageSize && c.cfg.MaxPages >= 2 {
		out = append(out, 2)
	}
	return out
}

// parse turns a stored docket page into filing records, plus an
// interconnection-agreement record for every row whose description parses.
func (c *DocketCrawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key := job.Params["artifact"]
	cn := job.Params["control_number"]
	if key == "" || cn == "" {
		return core.Result{}, fmt.Errorf("%w: parse job needs artifact and control_number params", ErrBadJob)
	}
	body, meta, err := loadArtifact(ctx, deps, key)
	if err != nil {
		return core.Result{}, err
	}
	sourceURL := metaString(meta, "source_url")
	fetchedAt := metaTime(meta, "fetched_at", deps.Clock.Now())

	filings, err := c.ParseDocket(body, sourceURL, cn)
	if err != nil {
		return core.Result{}, err
	}

	// Every docket, and every page within a docket, is a separate parse job
	// writing into the one (source, dataset, dt=) partition, so both writers
	// below need the artifact key in their part names.
	disc := records.DiscriminatorFromKey(key)

	filingWriter, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source: Source, Dataset: DatasetDocketFiling, Partition: fetchedAt,
		Discriminator: disc,
	})
	if err != nil {
		return core.Result{}, err
	}
	defer func() { _ = filingWriter.Close(ctx) }()

	agreementWriter, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source: Source, Dataset: DatasetInterconnectionAgreement, Partition: fetchedAt,
		Discriminator: disc,
	})
	if err != nil {
		return core.Result{}, err
	}
	defer func() { _ = agreementWriter.Close(ctx) }()

	filingBuilder := records.Builder{
		Source: Source, Dataset: DatasetDocketFiling,
		SourceURL: sourceURL, ArtifactKey: key,
		FetchedAt: fetchedAt, SchemaVersion: SchemaVersion,
	}
	agreementBuilder := filingBuilder
	agreementBuilder.Dataset = DatasetInterconnectionAgreement

	agreements := 0
	for _, f := range filings {
		observed, _ := field.Date(f.FileStamp)
		naturalKey := []string{f.ControlNumber, f.ItemNumber}

		env, err := filingBuilder.Envelope(naturalKey, observed, f)
		if err != nil {
			return core.Result{}, err
		}
		if err := filingWriter.Write(ctx, env); err != nil {
			return core.Result{}, err
		}

		// Every row is emitted as a plain filing, including ones that parse as
		// agreements, so a parser miss never loses a filing.
		a, ok := ParseSGIA(f.FilingDescription, f.Party)
		if !ok {
			continue
		}
		agreements++
		env, err = agreementBuilder.Envelope(naturalKey, observed,
			InterconnectionAgreement{Filing: f, Agreement: a})
		if err != nil {
			return core.Result{}, err
		}
		if err := agreementWriter.Write(ctx, env); err != nil {
			return core.Result{}, err
		}
	}
	if err := filingWriter.Close(ctx); err != nil {
		return core.Result{}, err
	}
	if err := agreementWriter.Close(ctx); err != nil {
		return core.Result{}, err
	}

	keys := append(append([]string{}, filingWriter.Keys()...), agreementWriter.Keys()...)
	return core.Result{
		RecordKeys:  keys,
		RecordCount: filingWriter.Count() + agreementWriter.Count(),
		Notes: fmt.Sprintf("docket %s: %d filings, %d interconnection agreements",
			cn, len(filings), agreements),
	}, nil
}

// ParseDocket extracts the filings from a captured docket results page.
// controlNumber fills the column the docket view omits.
func (c *DocketCrawler) ParseDocket(body []byte, sourceURL, controlNumber string) ([]DocketFiling, error) {
	t, err := findResultsTable(body, sourceURL, DocketColumns)
	if err != nil {
		return nil, err
	}
	rows := t.RowMaps()
	out := make([]DocketFiling, 0, len(rows))
	for _, m := range rows {
		f := DocketFiling{
			ControlNumber:     controlNumber,
			ItemNumber:        field.Norm(m["Item"]),
			FileStamp:         field.Norm(m["File Stamp"]),
			Party:             field.Norm(m["Party"]),
			ItemType:          field.Norm(m["Item Type"]),
			FilingDescription: field.Norm(m["Filing Description"]),
		}
		// See isSpannedRow: the pager is a colspan row inside this same table
		// and otherwise parses as a filing whose every field is the pager text.
		if f.ItemNumber == "" || isSpannedRow(m, DocketColumns) {
			continue
		}
		f.DocumentsURL = c.cfg.BaseURL + PathDocuments + "?" + url.Values{
			"controlNumber": {f.ControlNumber},
			"itemNumber":    {f.ItemNumber},
		}.Encode()
		out = append(out, f)
	}
	if err := checkNotAllDropped(DatasetDocketFiling, sourceURL, len(rows), len(out)); err != nil {
		return nil, err
	}
	return out, nil
}
