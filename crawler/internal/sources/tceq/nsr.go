package tceq

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// NSRName is the registry key for the New Source Review crawler.
const NSRName = "tceq.nsr"

// NSRDataset is the dataset name for NSR applications.
const NSRDataset = "nsr_application"

// DefaultNSREndpoint is the ColdFusion endpoint the NSR permit search posts to.
// It is POST-only; a GET returns the search form rather than results.
const DefaultNSREndpoint = "https://www2.tceq.texas.gov/airperm/index.cfm"

// Unit IDs select which kind of emission unit an application covers. The unit
// filter is the single most important parameter in the whole query: without it
// a date-bounded search returns 2,230+ applications dominated by concrete batch
// plants and crematories, and the power projects are lost in the noise.
const (
	// UnitElectricGenerating is ELECTRIC GENERATING FACILITIES. This is the
	// primary filter — roughly 423 records for Jan 2025 to Aug 2026.
	UnitElectricGenerating = "8340"
	// UnitNaturalGasEGU is NATURAL GAS ELECTRIC GENERATING UNITS.
	UnitNaturalGasEGU = "15627"
	// UnitEnginesAndTurbines is ENGINES AND TURBINES, which catches
	// reciprocating-engine and simple-cycle installations that are not filed
	// under an electric-generation unit code.
	UnitEnginesAndTurbines = "7644"
)

// OmittedNumericParams are the search parameters that MUST NOT be sent at all
// when they have no value.
//
// The ColdFusion handler binds each of them to a CF_SQL_NUMERIC statement
// parameter without checking for the empty string first, so submitting
// "proj_id=" — which is what a browser form does, and what any naive
// form-encoding of the full parameter set produces — fails the whole request
// with:
//
//	Invalid data '' for CFSQLTYPE CF_SQL_NUMERIC
//
// Omitting the key entirely leaves the parameter undefined and the handler
// skips the predicate. [BuildForm] never emits these keys; there is a test that
// asserts it.
var OmittedNumericParams = []string{
	"proj_id",
	"tnrcc_region_cd",
	"account",
	"cn_ref_num_txt",
	"rn_ref_num_txt",
}

// RobotsDisallowed records that every path on the NSR host is excluded by
// robots.txt. See the package documentation for the verbatim rule. The registry
// and CLI use it to keep this source out of default runs.
const RobotsDisallowed = true

// ErrRobotsRestricted is returned when an NSR fetch is attempted without an
// explicit operator override. It is a policy refusal, not a transport failure:
// retrying will never help, and the job should not be redelivered.
var ErrRobotsRestricted = errors.New("tceq: NSR host disallows all crawling in robots.txt")

// ErrColdFusion is wrapped by every [CFError]. Use errors.Is to distinguish an
// application-level ColdFusion failure from an HTTP-level one: the endpoint
// returns 200 with an error page, so the status code alone reports success.
var ErrColdFusion = errors.New("tceq: ColdFusion error response")

// CFError reports that the endpoint returned a ColdFusion error page instead of
// results. The most common cause by far is sending one of
// [OmittedNumericParams] as an empty string.
type CFError struct {
	// URL is the endpoint that produced the error.
	URL string
	// Snippet is the leading text of the error page, for the log.
	Snippet string
	// EmptyNumeric is true when the page carries the CFSQLTYPE signature,
	// meaning an empty value reached a numeric bind parameter.
	EmptyNumeric bool
}

// Error implements the error interface.
func (e *CFError) Error() string {
	hint := ""
	if e.EmptyNumeric {
		hint = fmt.Sprintf(" (an empty value reached a CF_SQL_NUMERIC parameter; %s must be omitted entirely, not sent empty)",
			strings.Join(OmittedNumericParams, ", "))
	}
	return fmt.Sprintf("tceq: %s returned a ColdFusion error page%s: %s", e.URL, hint, e.Snippet)
}

// Unwrap makes errors.Is(err, ErrColdFusion) match.
func (e *CFError) Unwrap() error { return ErrColdFusion }

// cfErrorMarkers are substrings that identify a ColdFusion error page. The
// endpoint serves them with HTTP 200, so the body is the only signal.
var cfErrorMarkers = []string{
	"CFSQLTYPE",
	"Error Occurred While Processing Request",
	"cfquery",
}

// detectColdFusionError returns a non-nil *CFError when body is an error page.
// It inspects only the first 8 KiB: an error page is small, and a legitimate
// multi-megabyte export must not be scanned end to end for a substring that
// could occur inside a project name.
func detectColdFusionError(url string, body []byte) *CFError {
	head := body
	if len(head) > 8<<10 {
		head = head[:8<<10]
	}
	s := string(head)
	found := false
	emptyNumeric := strings.Contains(s, "CFSQLTYPE")
	for _, m := range cfErrorMarkers {
		if strings.Contains(s, m) {
			found = true
			break
		}
	}
	if !found {
		return nil
	}
	return &CFError{URL: url, Snippet: snippet(s), EmptyNumeric: emptyNumeric}
}

// snippet collapses whitespace and truncates for a log line.
func snippet(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 240 {
		s = s[:240] + "…"
	}
	return s
}

// NSRConfig configures [NSRCrawler]. The zero value is usable: [NewNSR] fills
// every field with the documented default.
type NSRConfig struct {
	// UnitIDs are the emission-unit filters to query, one fetch job each.
	// Defaults to {[UnitElectricGenerating]}. Making this a list rather than a
	// single value is deliberate: a natural-gas peaker and a data-centre genset
	// farm file under different unit codes, and a run that covers only one of
	// them silently under-reports.
	UnitIDs []string

	// ProjectStatus is the proj_status_txt filter. Defaults to "PENDING",
	// which is the set that matters for a forward-looking pipeline. Set it to
	// the empty string to drop the predicate and retrieve every status.
	ProjectStatus string

	// Endpoint overrides [DefaultNSREndpoint]. Tests point it at an httptest
	// server.
	Endpoint string

	// LookbackDays bounds the date_range_from/date_range_to window relative to
	// the run time. Defaults to [DefaultNSRLookbackDays].
	LookbackDays int

	// AllowRobotsDisallowed opts in to fetching despite the host's blanket
	// robots.txt exclusion. Defaults to false, which makes a fetch fail with
	// [ErrRobotsRestricted]. Setting it true is an operator decision to
	// override a published exclusion and is deliberately noisy to grep for.
	AllowRobotsDisallowed bool

	// SchemaVersion is stamped on every emitted envelope. Defaults to 1.
	SchemaVersion int
}

// DefaultNSRLookbackDays is the default fetch window: wide enough that a weekly
// run cannot skip a filing, narrow enough that the ColdFusion query returns.
const DefaultNSRLookbackDays = 400

// withDefaults returns a copy of cfg with every unset field filled in.
func (c NSRConfig) withDefaults() NSRConfig {
	if len(c.UnitIDs) == 0 {
		c.UnitIDs = []string{UnitElectricGenerating}
	} else {
		c.UnitIDs = append([]string(nil), c.UnitIDs...)
	}
	if c.ProjectStatus == "" {
		c.ProjectStatus = "PENDING"
	}
	if c.Endpoint == "" {
		c.Endpoint = DefaultNSREndpoint
	}
	if c.LookbackDays <= 0 {
		c.LookbackDays = DefaultNSRLookbackDays
	}
	if c.SchemaVersion <= 0 {
		c.SchemaVersion = 1
	}
	return c
}

// NSRCrawler fetches and parses the TCEQ New Source Review permit search.
// It implements [core.Crawler] and is safe for concurrent use.
type NSRCrawler struct {
	cfg NSRConfig
}

// NewNSR returns an NSR crawler. Registration is left to the caller so that the
// CLI and the Lambda handler wire it explicitly rather than through an init()
// side effect.
func NewNSR(cfg NSRConfig) *NSRCrawler {
	return &NSRCrawler{cfg: cfg.withDefaults()}
}

// compile-time assertion that the contract is satisfied.
var _ core.Crawler = (*NSRCrawler)(nil)

// Name returns the registry key, [NSRName].
func (c *NSRCrawler) Name() string { return NSRName }

// Config returns the effective configuration, defaults applied.
func (c *NSRCrawler) Config() NSRConfig { return c.cfg }

// RobotsRestricted reports that this source's host excludes all crawling in
// robots.txt, so a scheduler can drop it from default runs without needing to
// know why. It is constant, not derived from a live fetch: the fetch layer
// re-checks robots.txt on every request regardless.
func (c *NSRCrawler) RobotsRestricted() bool { return RobotsDisallowed }

// Seeds returns the jobs that start a full crawl: one discover job, which fans
// out into one fetch job per configured unit ID.
func (c *NSRCrawler) Seeds() []core.Job {
	return []core.Job{{
		Source:   NSRName,
		Kind:     core.KindDiscover,
		Priority: 10,
	}}
}

// BuildForm returns the exact application/x-www-form-urlencoded parameter set
// for one NSR query.
//
// Two properties matter and both are enforced by tests:
//
//  1. Every parameter in [OmittedNumericParams] is absent. Sending any of them
//     as an empty string fails the request with a CF_SQL_NUMERIC error.
//  2. The empty-valued *string* parameters (loc_cnty_name, addn_num_txt,
//     addn_id_typ_txt, cn_issue_to_txt, proj_typ_txt) ARE present. They are not
//     interchangeable with the numeric ones: the handler expects them to be
//     defined, and omitting them changes which predicates are applied.
//
// unitID may be empty, which drops the unit filter and returns every
// application in the window — useful for measuring what the filter excludes,
// never for a production run.
func BuildForm(unitID string, from, to time.Time, cfg NSRConfig) map[string]string {
	cfg = cfg.withDefaults()
	form := map[string]string{
		"fuseaction":      "airpermits.validate_search_criteria",
		"RequestTimeout":  "3000",
		"proj_status_txt": cfg.ProjectStatus,
		"date_option":     "rcv_dt",
		"date_range_from": from.Format(dateParam),
		"date_range_to":   to.Format(dateParam),
		"sort_dir":        "desc",
		"order_by":        "rcv_dt",
		"program":         "NSR",
		"out_form":        "text",

		// Empty-but-required string parameters. Unlike the numeric ones these
		// must be present; the handler tests them with len() rather than
		// isDefined().
		"loc_cnty_name":   "",
		"addn_num_txt":    "",
		"addn_id_typ_txt": "",
		"cn_issue_to_txt": "",
		"proj_typ_txt":    "",
	}
	if unitID != "" {
		form["unit_id"] = unitID
	}
	return form
}

// Handle executes one job. It dispatches on job.Kind:
//
//	discover → one fetch job per configured unit ID
//	fetch    → POST the search, store the response verbatim, enqueue a parse job
//	parse    → decode the stored pipe-delimited text into records
//
// Handle is idempotent: a re-run stores the same content-addressed key and
// emits the same RecordIDs.
func (c *NSRCrawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(ctx, job, deps)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("tceq: %s: unsupported job kind %q", NSRName, job.Kind)
	}
}

// discover fans out one fetch job per unit ID over a single date window.
func (c *NSRCrawler) discover(_ context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	to := now(deps)
	if to.IsZero() {
		return core.Result{}, fmt.Errorf("tceq: %s: discover needs a clock", NSRName)
	}
	from := to.AddDate(0, 0, -c.cfg.LookbackDays)
	if v := strings.TrimSpace(job.Params[ParamFrom]); v != "" {
		t, err := time.Parse(dateParam, v)
		if err != nil {
			return core.Result{}, fmt.Errorf("tceq: %s: bad %s param %q: %w", NSRName, ParamFrom, v, err)
		}
		from = t
	}
	if v := strings.TrimSpace(job.Params[ParamTo]); v != "" {
		t, err := time.Parse(dateParam, v)
		if err != nil {
			return core.Result{}, fmt.Errorf("tceq: %s: bad %s param %q: %w", NSRName, ParamTo, v, err)
		}
		to = t
	}

	jobs := make([]core.Job, 0, len(c.cfg.UnitIDs))
	for _, unit := range c.cfg.UnitIDs {
		jobs = append(jobs, core.Job{
			Source: NSRName,
			Kind:   core.KindFetch,
			Params: map[string]string{
				ParamUnitID: unit,
				ParamFrom:   from.Format(dateParam),
				ParamTo:     to.Format(dateParam),
			},
			EnqueuedAt: to,
		})
	}
	return core.Result{
		NextJobs: jobs,
		Notes: fmt.Sprintf("nsr discover: %d unit filter(s) over %s..%s",
			len(jobs), from.Format(dateParam), to.Format(dateParam)),
	}, nil
}

// fetch POSTs one search and stores the response verbatim.
func (c *NSRCrawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	log := logger(deps)

	// The gate. Nothing below this point runs without an explicit operator
	// override, because every path on www2.tceq.texas.gov is Disallow: / for
	// User-agent: *.
	if !c.cfg.AllowRobotsDisallowed {
		return core.Result{}, fmt.Errorf(
			"%w: %s excludes every path for every agent; set NSRConfig.AllowRobotsDisallowed "+
				"to override deliberately, or run the parse stage against already-captured artifacts",
			ErrRobotsRestricted, c.cfg.Endpoint)
	}

	unit := strings.TrimSpace(job.Params[ParamUnitID])
	from, to, err := jobWindow(job, deps, c.cfg.LookbackDays)
	if err != nil {
		return core.Result{}, err
	}

	if deps.HTTP == nil {
		return core.Result{}, fmt.Errorf("tceq: %s: nil HTTP client", NSRName)
	}
	resp, err := deps.HTTP.Do(ctx, core.Request{
		Method:     "POST",
		URL:        c.cfg.Endpoint,
		FormValues: BuildForm(unit, from, to, c.cfg),
		// Deliberate operator override of a blanket robots.txt exclusion
		// (www2.tceq.texas.gov: "User-agent: *" / "Disallow: /"). This is the
		// only call site in the package that sets it, and it is only reachable
		// when NSRConfig.AllowRobotsDisallowed was set explicitly.
		AllowRobotsDisallowed: true,
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("tceq: %s: fetch: %w", NSRName, err)
	}
	if resp.NotModified {
		return core.Result{NotModified: true, Notes: "nsr: content unchanged"}, nil
	}
	if cfErr := detectColdFusionError(resp.FinalURL, resp.Body); cfErr != nil {
		return core.Result{}, cfErr
	}

	fetchedAt := resp.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = now(deps)
	}
	filename := fmt.Sprintf("nsr-%s-%s.txt", orDefault(unit, "all"), fetchedAt.UTC().Format("20060102T150405Z"))
	key := artifactKey(NSRDataset, fetchedAt, resp.Body, filename)
	meta := map[string]string{
		MetaSourceURL: resp.FinalURL,
		MetaFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
		MetaDataset:   NSRDataset,
		MetaUnitID:    unit,
	}
	existed, err := storeArtifact(ctx, deps.Store, key, resp.Body, meta)
	if err != nil {
		return core.Result{}, err
	}
	if existed {
		log.Info("nsr artifact already stored", "key", key, "unit_id", unit)
	}

	return core.Result{
		ArtifactKeys: []string{key},
		NotModified:  existed,
		NextJobs: []core.Job{{
			Source: NSRName,
			Kind:   core.KindParse,
			Params: map[string]string{
				ParamArtifactKey: key,
				ParamUnitID:      unit,
				ParamSourceURL:   resp.FinalURL,
				ParamFetchedAt:   meta[MetaFetchedAt],
			},
			EnqueuedAt: fetchedAt,
		}},
		Notes: fmt.Sprintf("nsr fetch: unit_id=%s %d bytes", orDefault(unit, "(none)"), len(resp.Body)),
	}, nil
}

// parse decodes a stored artifact into records.
func (c *NSRCrawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key := strings.TrimSpace(job.Params[ParamArtifactKey])
	if key == "" {
		return core.Result{}, fmt.Errorf("tceq: %s: parse job has no %s param", NSRName, ParamArtifactKey)
	}
	body, meta, err := loadArtifact(ctx, deps.Store, key)
	if err != nil {
		return core.Result{}, err
	}
	sourceURL, fetchedAt, err := provenance(job, meta)
	if err != nil {
		return core.Result{}, err
	}
	unit := strings.TrimSpace(job.Params[ParamUnitID])
	if unit == "" {
		unit = strings.TrimSpace(meta[MetaUnitID])
	}
	return ParseNSR(ctx, body, NSRParseOptions{
		Store:         deps.Store,
		Log:           logger(deps),
		SourceURL:     sourceURL,
		ArtifactKey:   key,
		FetchedAt:     fetchedAt,
		UnitID:        unit,
		SchemaVersion: c.cfg.SchemaVersion,
	})
}

// jobWindow resolves the from/to date parameters of a fetch job, defaulting to
// a lookback window ending now.
func jobWindow(job core.Job, deps core.Deps, lookbackDays int) (from, to time.Time, err error) {
	to = now(deps)
	if v := strings.TrimSpace(job.Params[ParamTo]); v != "" {
		to, err = time.Parse(dateParam, v)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("tceq: bad %s param %q: %w", ParamTo, v, err)
		}
	}
	if to.IsZero() {
		return time.Time{}, time.Time{}, fmt.Errorf("tceq: fetch needs a %s param or a clock", ParamTo)
	}
	from = to.AddDate(0, 0, -lookbackDays)
	if v := strings.TrimSpace(job.Params[ParamFrom]); v != "" {
		from, err = time.Parse(dateParam, v)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("tceq: bad %s param %q: %w", ParamFrom, v, err)
		}
	}
	if from.After(to) {
		return time.Time{}, time.Time{}, fmt.Errorf("tceq: %s (%s) is after %s (%s)",
			ParamFrom, from.Format(dateParam), ParamTo, to.Format(dateParam))
	}
	return from, to, nil
}

// orDefault returns s, or def when s is empty.
func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// itoa is strconv.Itoa under a shorter name, used for job params.
func itoa(i int) string { return strconv.Itoa(i) }
