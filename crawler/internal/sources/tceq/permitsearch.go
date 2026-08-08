package tceq

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// PermitSearchName is the registry key for the Permit Search crawler.
const PermitSearchName = "tceq.permitsearch"

// PermitSearchDataset is the dataset name for permit-search records.
const PermitSearchDataset = "permit_search"

// DefaultPermitSearchURL is the paginated search endpoint.
const DefaultPermitSearchURL = "https://permit-search.tceq.texas.gov/psp-webservices/v1/search/permitsWithPages"

// DefaultPermitSearchPageSize is the page size requested. The frontend uses 50;
// 200 was verified to work and cuts a statewide sweep from 45 requests to 12,
// which is the politer option against a government API.
const DefaultPermitSearchPageSize = 200

// MaxPermitSearchPageSize bounds a configured page size. The server has not
// been probed above 200 and a larger value risks an opaque failure mid-run.
const MaxPermitSearchPageSize = 200

// PermitSearchStatus values for the permitStatus filter.
const (
	// StatusNewApplication selects pending applications — the forward-looking
	// set. 2,230 statewide when verified on 2026-08-06.
	StatusNewApplication = "NEW APPLICATION"
	// StatusIssuedPermit selects permits already granted.
	StatusIssuedPermit = "ISSUED PERMIT"
	// StatusRenewalAmendment selects renewals and amendments.
	StatusRenewalAmendment = "RENEWAL/AMENDMENT"
)

// Air New Source media program selectors. The API has no permit-type or
// unit-rule filter at all, which is why it cannot replace the NSR query's
// unit_id targeting — it can only be narrowed to a whole program.
const (
	MediaAir             = "AIR"
	ProgramDescAirNewSrc = "Air New Source"
)

// PermitSearchRequiredFields are the response fields whose *absence* is treated
// as schema drift.
//
// Absence, not nullity: opCnNumber is null on every record observed live, and
// that is data, not drift. A key vanishing from the JSON means the API changed
// shape, and continuing would emit a run of records with silently empty
// coordinates — the exact failure this list exists to prevent.
var PermitSearchRequiredFields = []string{
	"addnId",
	"regEntId",
	"reRegNumber",
	"aiLatDecCoord",
	"aiLongDecCoord",
	"aiIssueToName",
	"aiNaicsCd",
	"pspStatusCd",
	"aiIdNumber",
	"aiCnty",
	"opCnNumber",
}

// PermitSearchRecord is one permit-search result.
//
// Every string field is normalised on decode: the API pads values inside the
// JSON itself ("AIR  ", "ACTIVE    ", and trailing spaces on most addresses),
// and an unnormalised value fails every equality comparison a consumer will
// write.
type PermitSearchRecord struct {
	// AddnID is the unique row key. reRegNumber is NOT unique — one site
	// routinely carries a registration, a PSD permit and a GHG PSD permit as
	// three separate rows sharing an RN — so the RecordID derives from this.
	AddnID int64 `json:"addn_id"`
	// RegEntID is the internal regulated-entity id. Stable per site, so it
	// repeats across the rows that share an RN.
	RegEntID int64 `json:"reg_ent_id"`

	// RegNumber is reRegNumber, the RN. This is the join key to
	// [NSRApplication.RN].
	RegNumber string `json:"re_reg_number"`
	// Latitude and Longitude are the reason this endpoint exists: the NSR
	// export carries no coordinates at all.
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`

	// IssueToName is the entity the authorisation is issued to — in practice
	// the operating company, and often more specific than the site name.
	IssueToName string `json:"issue_to_name"`
	// AffiliationBeginDate is aiIssueToBeginDt.
	//
	// It is the date the ENTITY AFFILIATION began, NOT the date the
	// application was received. Conflating it with
	// [NSRApplication.ReceivedDate] would misdate every project in the
	// pipeline, sometimes by years. It is used as an ObservedAt fallback only
	// because the endpoint publishes no application date at all, and that
	// fallback is documented rather than silent.
	AffiliationBeginDate time.Time `json:"affiliation_begin_date"`

	NaicsCode string `json:"naics_code"`
	NaicsDesc string `json:"naics_desc"`
	// StatusCode is pspStatusCd: NEW APPLICATION, ISSUED PERMIT or
	// RENEWAL/AMENDMENT.
	StatusCode string `json:"status_code"`
	// IDNumber is aiIdNumber — the permit or registration number, e.g.
	// "PSDTX1692" or "182467".
	IDNumber string `json:"id_number"`
	// IDTypeName distinguishes a PERMIT from a REGISTRATION.
	IDTypeName string `json:"id_type_name"`

	// OpCnNumber, OpCnName and OpCnRole are the operator Customer Number
	// fields, the intended CN join leg.
	//
	// They were null in all 250 records sampled live on 2026-08-06. They are
	// decoded and carried anyway so that the day TCEQ populates them the join
	// starts working with no code change, and so that coverage is measurable
	// rather than assumed.
	OpCnNumber string `json:"op_cn_number"`
	OpCnName   string `json:"op_cn_name"`
	OpCnRole   string `json:"op_cn_role"`

	County        string `json:"county"`
	RegEntName    string `json:"re_name"`
	PermittedName string `json:"ai_permitted_name"`
	ProgramCode   string `json:"program_code"`
	MediaCode     string `json:"media_code"`
	Location      string `json:"location"`
	City          string `json:"city"`
	Zip           string `json:"zip"`
	State         string `json:"state"`
	Region        string `json:"region"`
	IndustryGroup string `json:"industry_group"`
}

// NaturalKey returns the key parts identifying this row. AddnID alone is unique
// across the pages sampled; RegNumber is included so a RecordID remains
// meaningful in a dump and so two rows could never collide if AddnID were ever
// reused across sites.
func (r PermitSearchRecord) NaturalKey() []string {
	return []string{strconv.FormatInt(r.AddnID, 10), r.RegNumber}
}

// psRaw mirrors the wire format. It is separate from [PermitSearchRecord]
// because the wire names are neither idiomatic nor stable, and because every
// string needs normalising on the way across.
type psRaw struct {
	AddnID           int64    `json:"addnId"`
	RegEntID         int64    `json:"regEntId"`
	ReRegNumber      string   `json:"reRegNumber"`
	AiLatDecCoord    *float64 `json:"aiLatDecCoord"`
	AiLongDecCoord   *float64 `json:"aiLongDecCoord"`
	AiIssueToName    string   `json:"aiIssueToName"`
	AiIssueToBeginDt string   `json:"aiIssueToBeginDt"`
	AiNaicsCd        string   `json:"aiNaicsCd"`
	AiNaicsDesc      string   `json:"aiNaicsDesc"`
	PspStatusCd      string   `json:"pspStatusCd"`
	AiIdNumber       string   `json:"aiIdNumber"`
	AiIdTypName      string   `json:"aiIdTypName"`
	OpCnNumber       string   `json:"opCnNumber"`
	OpCnName         string   `json:"opCnName"`
	OpCnRole         string   `json:"opCnRole"`
	AiCnty           string   `json:"aiCnty"`
	ReName           string   `json:"reName"`
	AiPermittedName  string   `json:"aiPermittedName"`
	AiPgmCd          string   `json:"aiPgmCd"`
	AiMediaCd        string   `json:"aiMediaCd"`
	AiLocation       string   `json:"aiLocation"`
	AiCityName       string   `json:"aiCityName"`
	AiZipCd          string   `json:"aiZipCd"`
	AiState          string   `json:"aiState"`
	ReRegion         string   `json:"reRegion"`
	AiIndustryGroup  string   `json:"aiIndustryGroup"`
}

// chicago is the zone the API reports wall-clock timestamps in. It carries no
// offset ("2025-09-29T00:00:00.000"), so a zone must be supplied or the value
// silently becomes UTC and shifts by five or six hours.
var chicago = mustLoadChicago()

// mustLoadChicago resolves America/Chicago, falling back to a fixed -06:00 zone
// when the platform has no tzdata (a scratch Lambda image, for instance).
// Failing to a fixed offset is better than failing to UTC: the error is at most
// an hour across a DST boundary rather than a whole working day.
func mustLoadChicago() *time.Location {
	if loc, err := time.LoadLocation("America/Chicago"); err == nil {
		return loc
	}
	return time.FixedZone("CST", -6*60*60)
}

// toRecord converts a wire record, normalising every string.
func (r psRaw) toRecord() PermitSearchRecord {
	out := PermitSearchRecord{
		AddnID:        r.AddnID,
		RegEntID:      r.RegEntID,
		RegNumber:     strings.ToUpper(field.Norm(r.ReRegNumber)),
		IssueToName:   field.Norm(r.AiIssueToName),
		NaicsCode:     field.Norm(r.AiNaicsCd),
		NaicsDesc:     field.Norm(r.AiNaicsDesc),
		StatusCode:    field.Norm(r.PspStatusCd),
		IDNumber:      field.Norm(r.AiIdNumber),
		IDTypeName:    field.Norm(r.AiIdTypName),
		OpCnNumber:    strings.ToUpper(field.Norm(r.OpCnNumber)),
		OpCnName:      field.Norm(r.OpCnName),
		OpCnRole:      field.Norm(r.OpCnRole),
		County:        field.Norm(r.AiCnty),
		RegEntName:    field.Norm(r.ReName),
		PermittedName: field.Norm(r.AiPermittedName),
		ProgramCode:   field.Norm(r.AiPgmCd),
		MediaCode:     field.Norm(r.AiMediaCd),
		Location:      field.Norm(r.AiLocation),
		City:          field.Norm(r.AiCityName),
		Zip:           field.Norm(r.AiZipCd),
		State:         field.Norm(r.AiState),
		Region:        field.Norm(r.ReRegion),
		IndustryGroup: field.Norm(r.AiIndustryGroup),
	}
	if r.AiLatDecCoord != nil {
		out.Latitude = *r.AiLatDecCoord
	}
	if r.AiLongDecCoord != nil {
		out.Longitude = *r.AiLongDecCoord
	}
	// Errors are swallowed deliberately: an unparseable affiliation date is a
	// missing optional field, and field.DateIn already maps the null sentinels
	// to the zero time.
	if t, err := field.DateIn(r.AiIssueToBeginDt, chicago); err == nil {
		out.AffiliationBeginDate = t
	}
	return out
}

// HasCoordinates reports whether the record carries a usable location. A record
// at 0,0 is missing coordinates, not sited in the Gulf of Guinea.
func (r PermitSearchRecord) HasCoordinates() bool {
	return r.Latitude != 0 || r.Longitude != 0
}

// psPage is the Spring Data Page envelope the endpoint returns.
type psPage struct {
	Content          []json.RawMessage `json:"content"`
	TotalElements    int               `json:"totalElements"`
	TotalPages       int               `json:"totalPages"`
	Size             int               `json:"size"`
	Number           int               `json:"number"`
	NumberOfElements int               `json:"numberOfElements"`
	First            bool              `json:"first"`
	Last             bool              `json:"last"`
	Empty            bool              `json:"empty"`
}

// psQuery is the search request body.
//
// Radius, Latitude and Longitude are pointers so they marshal as literal JSON
// null in statewide mode. They must not be omitted: the handler distinguishes
// "null" (no geographic filter) from absent, and omitting them returns a
// geographically empty result rather than the whole state.
type psQuery struct {
	Keyword           string        `json:"keyword"`
	NormalizedAddress string        `json:"normalizedAddress"`
	Radius            *float64      `json:"radius"`
	Latitude          *float64      `json:"latitude"`
	Longitude         *float64      `json:"longitude"`
	PermitStatus      []string      `json:"permitStatus"`
	MediaPrograms     []psMediaProg `json:"mediaPrograms"`
	Pageable          psPageable    `json:"pageable"`
}

// psMediaProg selects a media (AIR) and one or more program descriptions.
type psMediaProg struct {
	MediaCd     string   `json:"mediaCd"`
	ProgramDesc []string `json:"programDesc"`
}

// psPageable is the pagination request.
type psPageable struct {
	Paged      bool `json:"paged"`
	PageNumber int  `json:"pageNumber"`
	PageSize   int  `json:"pageSize"`
}

// PermitSearchConfig configures [PermitSearchCrawler]. The zero value is usable.
type PermitSearchConfig struct {
	// URL overrides [DefaultPermitSearchURL].
	URL string
	// Token configures the bearer-token source.
	Token TokenConfig
	// PageSize is the requested page size, clamped to
	// [MaxPermitSearchPageSize]. Zero means [DefaultPermitSearchPageSize].
	PageSize int
	// PermitStatus filters by status. Nil means {[StatusNewApplication]}.
	PermitStatus []string
	// ProgramDesc filters within the AIR media. Nil means
	// {[ProgramDescAirNewSrc]}.
	ProgramDesc []string
	// SchemaVersion is stamped on every emitted envelope. Zero means 1.
	SchemaVersion int
}

// withDefaults returns a copy of cfg with every unset field filled in.
func (c PermitSearchConfig) withDefaults() PermitSearchConfig {
	if c.URL == "" {
		c.URL = DefaultPermitSearchURL
	}
	if c.PageSize <= 0 {
		c.PageSize = DefaultPermitSearchPageSize
	}
	if c.PageSize > MaxPermitSearchPageSize {
		c.PageSize = MaxPermitSearchPageSize
	}
	if len(c.PermitStatus) == 0 {
		c.PermitStatus = []string{StatusNewApplication}
	} else {
		c.PermitStatus = append([]string(nil), c.PermitStatus...)
	}
	if len(c.ProgramDesc) == 0 {
		c.ProgramDesc = []string{ProgramDescAirNewSrc}
	} else {
		c.ProgramDesc = append([]string(nil), c.ProgramDesc...)
	}
	if c.SchemaVersion <= 0 {
		c.SchemaVersion = 1
	}
	return c
}

// PermitSearchCrawler fetches and parses the TCEQ Permit Search JSON API. It
// implements [core.Crawler].
//
// Unlike [NSRCrawler] this host permits crawling, so no override is involved.
type PermitSearchCrawler struct {
	cfg   PermitSearchConfig
	token *TokenSource

	// tokenOnce guards lazy construction of the token source, which needs the
	// HTTP client and clock that only arrive with core.Deps.
	tokenFor func(deps core.Deps) *TokenSource
}

// NewPermitSearch returns a permit-search crawler.
func NewPermitSearch(cfg PermitSearchConfig) *PermitSearchCrawler {
	c := &PermitSearchCrawler{cfg: cfg.withDefaults()}
	c.tokenFor = c.defaultTokenFor
	return c
}

var _ core.Crawler = (*PermitSearchCrawler)(nil)

// Name returns the registry key, [PermitSearchName].
func (c *PermitSearchCrawler) Name() string { return PermitSearchName }

// Config returns the effective configuration, defaults applied.
func (c *PermitSearchCrawler) Config() PermitSearchConfig { return c.cfg }

// RobotsRestricted reports false: permit-search.tceq.texas.gov permits
// crawling, unlike the NSR host. Provided so a scheduler can treat both
// crawlers uniformly.
func (c *PermitSearchCrawler) RobotsRestricted() bool { return false }

// SetTokenSource replaces the token source. Tests use it to inject a source
// with a controlled clock; production code should not need it.
func (c *PermitSearchCrawler) SetTokenSource(ts *TokenSource) {
	c.token = ts
	c.tokenFor = func(core.Deps) *TokenSource { return ts }
}

// defaultTokenFor lazily builds a token source from the injected dependencies.
// One source is shared across every page of a run, which is the point: a token
// is fetched once and reused, not fetched per page.
func (c *PermitSearchCrawler) defaultTokenFor(deps core.Deps) *TokenSource {
	if c.token == nil {
		c.token = NewTokenSource(deps.HTTP, deps.Clock, c.cfg.Token)
	}
	return c.token
}

// Seeds returns the jobs that start a full crawl.
func (c *PermitSearchCrawler) Seeds() []core.Job {
	return []core.Job{{
		Source:   PermitSearchName,
		Kind:     core.KindDiscover,
		Priority: 5,
	}}
}

// buildQuery returns the request body for one page.
//
// Statewide mode is radius, latitude and longitude all null — the pointers stay
// nil so encoding/json writes literal nulls.
func (c *PermitSearchConfig) buildQuery(page int) psQuery {
	return psQuery{
		Keyword:           "",
		NormalizedAddress: "",
		Radius:            nil,
		Latitude:          nil,
		Longitude:         nil,
		PermitStatus:      c.PermitStatus,
		MediaPrograms:     []psMediaProg{{MediaCd: MediaAir, ProgramDesc: c.ProgramDesc}},
		Pageable:          psPageable{Paged: true, PageNumber: page, PageSize: c.PageSize},
	}
}

// BuildQueryJSON returns the marshalled request body for one page. It is
// exported so a test can assert the statewide nulls survive marshalling — the
// difference between `"radius":null` and an omitted key is the difference
// between a statewide sweep and an empty result.
func BuildQueryJSON(cfg PermitSearchConfig, page int) ([]byte, error) {
	cfg = cfg.withDefaults()
	return json.Marshal(cfg.buildQuery(page))
}

// Handle executes one job.
//
//	discover → a fetch job for page 0
//	fetch    → POST one page, store it verbatim, enqueue its parse job and,
//	           unless it was the last page, a fetch job for the next page
//	parse    → decode a stored page into records
//
// Pagination fans out through the queue rather than looping in-process. That is
// what makes a 12-page sweep resumable: a worker that dies on page 7 loses one
// page, not the run, and each page is an independently replayable artifact.
func (c *PermitSearchCrawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(job)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("tceq: %s: unsupported job kind %q", PermitSearchName, job.Kind)
	}
}

// discover enqueues the first page. Later pages are enqueued by the fetch that
// reads the page before them, because only the response knows how many there
// are.
func (c *PermitSearchCrawler) discover(job core.Job) (core.Result, error) {
	page := 0
	if v := strings.TrimSpace(job.Params[ParamPage]); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return core.Result{}, fmt.Errorf("tceq: %s: bad %s param %q", PermitSearchName, ParamPage, v)
		}
		page = n
	}
	return core.Result{
		NextJobs: []core.Job{{
			Source: PermitSearchName,
			Kind:   core.KindFetch,
			Params: map[string]string{
				ParamPage:     itoa(page),
				ParamPageSize: itoa(c.cfg.PageSize),
			},
		}},
		Notes: fmt.Sprintf("permitsearch discover: starting at page %d, size %d", page, c.cfg.PageSize),
	}, nil
}

// fetch retrieves one page, retrying once on an auth failure with a fresh token.
func (c *PermitSearchCrawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	log := logger(deps)
	if deps.HTTP == nil {
		return core.Result{}, fmt.Errorf("tceq: %s: nil HTTP client", PermitSearchName)
	}

	page := 0
	if v := strings.TrimSpace(job.Params[ParamPage]); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return core.Result{}, fmt.Errorf("tceq: %s: bad %s param %q", PermitSearchName, ParamPage, v)
		}
		page = n
	}
	cfg := c.cfg
	if v := strings.TrimSpace(job.Params[ParamPageSize]); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.PageSize = min(n, MaxPermitSearchPageSize)
		}
	}

	body, err := json.Marshal(cfg.buildQuery(page))
	if err != nil {
		return core.Result{}, fmt.Errorf("tceq: %s: marshal query: %w", PermitSearchName, err)
	}

	ts := c.tokenFor(deps)
	resp, err := c.doSearch(ctx, ts, cfg.URL, body)
	if err != nil {
		return core.Result{}, err
	}

	var pg psPage
	if err := json.Unmarshal(resp.Body, &pg); err != nil {
		return core.Result{}, fmt.Errorf("tceq: %s: page %d: decode envelope: %w", PermitSearchName, page, err)
	}

	fetchedAt := resp.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = now(deps)
	}
	filename := fmt.Sprintf("permitsearch-p%04d.json", page)
	key := artifactKey(PermitSearchDataset, fetchedAt, resp.Body, filename)
	meta := map[string]string{
		MetaSourceURL: resp.FinalURL,
		MetaFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
		MetaDataset:   PermitSearchDataset,
		MetaPage:      itoa(page),
	}
	existed, err := storeArtifact(ctx, deps.Store, key, resp.Body, meta)
	if err != nil {
		return core.Result{}, err
	}

	next := []core.Job{{
		Source: PermitSearchName,
		Kind:   core.KindParse,
		Params: map[string]string{
			ParamArtifactKey: key,
			ParamPage:        itoa(page),
			ParamSourceURL:   resp.FinalURL,
			ParamFetchedAt:   meta[MetaFetchedAt],
		},
		EnqueuedAt: fetchedAt,
	}}

	// Stop on either signal. Trusting `last` alone would loop forever if the
	// field ever stopped being set; trusting the count alone would over-fetch
	// if totalPages were stale. Requiring both to say "more" is the safe
	// intersection.
	more := !pg.Last && page+1 < pg.TotalPages
	if more {
		next = append(next, core.Job{
			Source: PermitSearchName,
			Kind:   core.KindFetch,
			Params: map[string]string{
				ParamPage:     itoa(page + 1),
				ParamPageSize: itoa(cfg.PageSize),
			},
			EnqueuedAt: fetchedAt,
		})
	}
	log.Debug("permitsearch page fetched", "page", page, "of", pg.TotalPages,
		"elements", pg.NumberOfElements, "total", pg.TotalElements, "cached", existed)

	return core.Result{
		ArtifactKeys: []string{key},
		NotModified:  existed,
		NextJobs:     next,
		Notes: fmt.Sprintf("permitsearch fetch: page %d/%d, %d of %d elements",
			page, pg.TotalPages, pg.NumberOfElements, pg.TotalElements),
	}, nil
}

// authRetryStatuses are the responses that mean "your token is no longer good".
// A revoked-early token returns 403 with an empty body; 401 is included because
// it is the conventional answer and the API is unversioned.
var authRetryStatuses = map[int]bool{
	http.StatusUnauthorized: true,
	http.StatusForbidden:    true,
}

// doSearch POSTs one page. On 401 or 403 it invalidates the cached token,
// fetches a new one and retries the same page exactly once — a token can be
// revoked before its stated expiry, and a mid-run expiry must not lose the
// page. A second failure is returned: retrying further would be a loop.
func (c *PermitSearchCrawler) doSearch(ctx context.Context, ts *TokenSource, url string, body []byte) (*core.Response, error) {
	for attempt := range 2 {
		tok, err := ts.Get(ctx)
		if err != nil {
			return nil, err
		}
		resp, err := ts.http.Do(ctx, core.Request{
			Method: "POST",
			URL:    url,
			Headers: map[string]string{
				"Content-Type": "application/json",
				// The "Bearer " prefix is mandatory: the bare token is
				// rejected with 403 and an empty body.
				"Authorization": "Bearer " + tok,
				// Mandatory. Without it the API returns 400 with
				// "Required header 'AppName' is not present."
				"AppName": AppName,
			},
			Body: body,
		})
		if err == nil {
			return resp, nil
		}
		if resp != nil && authRetryStatuses[resp.StatusCode] && attempt == 0 {
			ts.Invalidate()
			continue
		}
		return nil, fmt.Errorf("tceq: %s: search: %w", PermitSearchName, err)
	}
	return nil, fmt.Errorf("tceq: %s: search: authentication failed after a token refresh", PermitSearchName)
}

// parse decodes a stored page into records.
func (c *PermitSearchCrawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key := strings.TrimSpace(job.Params[ParamArtifactKey])
	if key == "" {
		return core.Result{}, fmt.Errorf("tceq: %s: parse job has no %s param", PermitSearchName, ParamArtifactKey)
	}
	body, meta, err := loadArtifact(ctx, deps.Store, key)
	if err != nil {
		return core.Result{}, err
	}
	sourceURL, fetchedAt, err := provenance(job, meta)
	if err != nil {
		return core.Result{}, err
	}
	return ParsePermitSearch(ctx, body, PermitSearchParseOptions{
		Store:         deps.Store,
		Log:           logger(deps),
		SourceURL:     sourceURL,
		ArtifactKey:   key,
		FetchedAt:     fetchedAt,
		SchemaVersion: c.cfg.SchemaVersion,
	})
}

// PermitSearchParseOptions carries everything [ParsePermitSearch] needs beyond
// the bytes.
type PermitSearchParseOptions struct {
	// Store receives the emitted record batches.
	Store records.ObjectPutter
	// Log receives coverage warnings.
	Log core.Logger
	// SourceURL and ArtifactKey are stamped on every envelope.
	SourceURL, ArtifactKey string
	// FetchedAt is the provenance timestamp and the dt= partition.
	FetchedAt time.Time
	// SchemaVersion is stamped on every envelope. Zero means 1.
	SchemaVersion int
}

// DecodePermitSearch decodes one stored page into records without writing
// anything. It is the pure function [ParsePermitSearch] is built on, and is
// what [Join] and tests use.
//
// It returns a [SchemaDriftError] when a record is missing any of
// [PermitSearchRequiredFields]. Only the first record is checked for drift: the
// API returns a homogeneous projection, so checking every record would multiply
// the cost of a 2,230-element sweep for no additional signal.
func DecodePermitSearch(body []byte) ([]PermitSearchRecord, PageInfo, error) {
	var pg psPage
	if err := json.Unmarshal(body, &pg); err != nil {
		return nil, PageInfo{}, fmt.Errorf("tceq: %s: decode envelope: %w", PermitSearchDataset, err)
	}
	info := PageInfo{
		Number:        pg.Number,
		Size:          pg.Size,
		TotalPages:    pg.TotalPages,
		TotalElements: pg.TotalElements,
		Last:          pg.Last,
	}
	if len(pg.Content) > 0 {
		if err := checkPermitSearchFields(pg.Content[0]); err != nil {
			return nil, info, err
		}
	}
	out := make([]PermitSearchRecord, 0, len(pg.Content))
	for i, raw := range pg.Content {
		var r psRaw
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, info, fmt.Errorf("tceq: %s: page %d record %d: %w",
				PermitSearchDataset, pg.Number, i, err)
		}
		out = append(out, r.toRecord())
	}
	return out, info, nil
}

// PageInfo reports the pagination state of a decoded page.
type PageInfo struct {
	Number        int  `json:"number"`
	Size          int  `json:"size"`
	TotalPages    int  `json:"total_pages"`
	TotalElements int  `json:"total_elements"`
	Last          bool `json:"last"`
}

// checkPermitSearchFields verifies every required key is present in a record.
// A key present with a null value passes: null is data. A key that is gone is
// drift.
func checkPermitSearchFields(raw json.RawMessage) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("tceq: %s: record is not an object: %w", PermitSearchDataset, err)
	}
	var missing []string
	for _, k := range PermitSearchRequiredFields {
		if _, ok := m[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return &SchemaDriftError{Dataset: PermitSearchDataset, Missing: missing}
}

// ParsePermitSearch decodes a stored page and writes the records.
//
// ObservedAt is [PermitSearchRecord.AffiliationBeginDate], which is an
// affiliation date and not an application date. That substitution is the least
// wrong option available — the endpoint publishes no application date at all —
// and it is recorded here rather than left for a reader to infer.
func ParsePermitSearch(ctx context.Context, body []byte, opt PermitSearchParseOptions) (core.Result, error) {
	if opt.Log == nil {
		opt.Log = nopLogger{}
	}
	recs, info, err := DecodePermitSearch(body)
	if err != nil {
		return core.Result{}, err
	}

	b := records.Builder{
		Source:        Source,
		Dataset:       PermitSearchDataset,
		SourceURL:     opt.SourceURL,
		ArtifactKey:   opt.ArtifactKey,
		FetchedAt:     opt.FetchedAt,
		SchemaVersion: opt.SchemaVersion,
	}
	w, err := records.NewBatchWriter(opt.Store, records.BatchConfig{
		Source:    Source,
		Dataset:   PermitSearchDataset,
		Partition: opt.FetchedAt,
		// The search is paginated and every page is its own parse job writing
		// into one partition — the case that lost 2,200 of 2,232 records.
		Discriminator: records.DiscriminatorFromKey(opt.ArtifactKey),
		Meta:          map[string]string{MetaPage: itoa(info.Number), MetaSourceURL: opt.SourceURL},
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("tceq: %s: %w", PermitSearchDataset, err)
	}
	defer func() { _ = w.Close(ctx) }()

	var withCN, withCoords int
	for _, r := range recs {
		if r.OpCnNumber != "" {
			withCN++
		}
		if r.HasCoordinates() {
			withCoords++
		}
		env, err := b.Envelope(r.NaturalKey(), r.AffiliationBeginDate, r)
		if err != nil {
			return core.Result{}, fmt.Errorf("tceq: %s: addnId %d: %w", PermitSearchDataset, r.AddnID, err)
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, fmt.Errorf("tceq: %s: addnId %d: %w", PermitSearchDataset, r.AddnID, err)
		}
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("tceq: %s: close: %w", PermitSearchDataset, err)
	}

	if len(recs) > 0 && withCN == 0 {
		opt.Log.Warn("tceq permitsearch: opCnNumber empty on every record — the CN join leg is inert; "+
			"join on reRegNumber (RN) instead",
			"page", info.Number, "records", len(recs))
	}
	if len(recs) > 0 && withCoords < len(recs) {
		opt.Log.Warn("tceq permitsearch: records without coordinates",
			"page", info.Number, "missing", len(recs)-withCoords, "of", len(recs))
	}

	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		Notes: fmt.Sprintf("permitsearch parse: page %d/%d, %d records, %d with coordinates, %d with opCnNumber",
			info.Number, info.TotalPages, len(recs), withCoords, withCN),
	}, nil
}
