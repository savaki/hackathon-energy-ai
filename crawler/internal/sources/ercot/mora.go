package ercot

// This file implements a second crawler in the ercot package: the Monthly
// Outlook for Resource Adequacy (MORA), registry name "ercot.mora".
//
// # Compliance: MORA has a fully robots-compliant network path — unlike GIS
//
// This is the headline finding, and it is the exact opposite of the GIS
// report's posture, so it is worth stating precisely. The GIS report's only two
// endpoints live under /misapp and /misdownload, both of which
// https://www.ercot.com/robots.txt disallows for "User-agent: *" — hence that
// crawler's drop-directory default and its RobotsRestricted() == true.
//
// MORA's endpoints are different paths on the same host, and NEITHER is
// disallowed. Verified live on 2026-08-08 against the robots.txt then being
// served:
//
//   - the discovery page is /gridinfo/resource. robots.txt disallows
//     /content/gridinfo but NOT /gridinfo — those are different path prefixes;
//   - the artifacts are /files/docs/{yyyy}/{mm}/{dd}/MORA_{Month}{Year}.{ext},
//     and no /files prefix appears in robots.txt at all.
//
// So this crawler needs no drop directory, no AllowRobotsDisallowed override
// and no operator ceremony: the fetch layer's default robots enforcement
// (core.Request.AllowRobotsDisallowed = false) passes cleanly, and
// [MORACrawler.RobotsRestricted] reports false. If ERCOT ever moves the report
// behind a disallowed prefix, the fetch layer refuses on its own and the error
// surfaces as fetch.ErrRobotsDisallowed — this crawler never overrides it.
//
// # What the source is
//
// MORA is ERCOT's forward-looking resource-adequacy report: one workbook per
// outlook month assessing whether expected capacity covers expected peak load,
// released roughly two months ahead (the October 2026 outlook was published
// 2026-08-07). Publication is targeted for the first Friday of each month, and
// ERCOT may repost a revised edition mid-month if material data errors are
// found (both facts from the workbook's own Cover sheet).
//
// Live inventory on 2026-08-08: 22 monthly editions, January 2025 through
// October 2026, each as a .pdf/.xlsx pair. Only the .xlsx is fetched — it is
// the data artifact — and the companion PDF's URL is recorded on every record
// (see [MORAEdition.PDFURL]) so a human can cite the narrative document.
//
// # Identity: outlook month vs publish date
//
// A MORA edition has two dates and both matter. The filename month
// (MORA_October2026.xlsx) is the OUTLOOK month — the month the report is
// about — and is the ordering key, playing the role [Period] plays for GIS.
// The /files/docs/{yyyy}/{mm}/{dd}/ URL prefix is the PUBLISH date, which
// keys the object layout exactly as PublishDate does for GIS. ObservedAt on
// every record is the publish date: that is when ERCOT asserted these facts,
// two months before the month they describe.
//
// # Idempotency
//
// Discovery consults the object store, not core.StateStore.Seen, to decide
// whether an edition is already captured: the stored artifact IS the ground
// truth, and a second ledger (Seen marks with a TTL) can disagree with it —
// e.g. claiming an edition was handled whose fetch job later failed. The
// object-store listing is a one-day prefix per edition, so this is a narrow
// check, and it is the same pattern the GIS crawler uses (storedArtifact).
// Job IDs are deterministic hashes of (source, kind, params), so re-enqueued
// duplicates are detectable by the queue as well.
//
// The remaining files are mora_edition.go (discovery-page parsing and edition
// identity), mora_parse.go (workbook parsing and payload types) and
// mora_test.go.

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// MORASource is the registry key of the MORA crawler. Records carry
// [EnvelopeSource] ("ercot") like every dataset in this package.
const MORASource = "ercot.mora"

// MORADiscoveryURL is the public Resource Adequacy page listing every MORA
// edition. Robots-allowed for all user agents; verified live 2026-08-08.
const MORADiscoveryURL = "https://www.ercot.com/gridinfo/resource"

// MORA dataset names. One concrete payload type per dataset — see
// mora_parse.go — per the hashing rule in core.Envelope.
const (
	// DatasetMORAOutlook is the deterministic-scenario "Loads and Resources"
	// stack from the Monthly Outlook sheet: peak load, the generation resource
	// stack, emergency resources and the CAFOR margins, one record per line
	// item.
	DatasetMORAOutlook = "mora_outlook"
	// DatasetMORACapacity is the Capacity by Resource Category sheet: installed
	// vs expected available MW per resource category, for operational and
	// planned resources.
	DatasetMORACapacity = "mora_capacity"
	// DatasetMORAResources is the Resource Details sheet: one record per
	// registered unit with its installed rating and outlook-month rating.
	DatasetMORAResources = "mora_resources"
	// DatasetMORAPRRM is the PRRM Percentile Results sheet: probabilistic
	// model deciles for hourly gross demand, hourly solar and wind generation,
	// and daily unplanned thermal outages.
	DatasetMORAPRRM = "mora_prrm"
)

// MORA-specific job parameter names. Period, publish date, force, limit and
// artifact-key parameters are shared with the GIS crawler (see keys.go).
const (
	// ParamXLSXURL is the absolute URL of the edition's .xlsx artifact.
	ParamXLSXURL = "xlsx_url"
	// ParamPDFURL is the absolute URL of the edition's companion PDF. Recorded
	// as provenance; never fetched.
	ParamPDFURL = "pdf_url"
)

// MetaPDFURL is the object-metadata key carrying the companion PDF's URL.
const MetaPDFURL = "pdf_url"

// moraRawPrefix is the object-key prefix for captured MORA artifacts,
// following docs/ARCHITECTURE.md's raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/
// layout with the PUBLISH date as the path.
const moraRawPrefix = "raw/ercot/mora/"

// MORAConfig tunes the MORA crawler. The zero value is the production
// configuration: there is deliberately no AllowRobotsDisallowed field here,
// because this source needs no such override (see the package comment above).
type MORAConfig struct {
	// DiscoveryURL overrides [MORADiscoveryURL]. Tests point it at an httptest
	// server; production leaves it empty.
	DiscoveryURL string

	// MaxEditions caps discovery to the newest N editions. Zero means every
	// edition listed, which is the default: the archive is only ~22 editions
	// and the month-over-month history is worth holding.
	MaxEditions int

	// SincePeriod restricts discovery to editions whose OUTLOOK month is at or
	// after this month. Zero value means no restriction.
	SincePeriod Period
}

// MORACrawler implements core.Crawler for the MORA report. It is stateless and
// safe for concurrent use; per-job state travels in core.Job.Params and the
// object store.
type MORACrawler struct {
	cfg MORAConfig
}

// compile-time proof that the implementation satisfies the contract.
var _ core.Crawler = (*MORACrawler)(nil)

// NewMORA returns a MORA crawler.
//
// Like [New], this package does not self-register: construct the crawler and
// register it where the process wires its dependencies:
//
//	m, err := ercot.NewMORA(ercot.MORAConfig{})
//	if err != nil { return err }
//	reg.Register(m)
func NewMORA(cfg MORAConfig) (*MORACrawler, error) {
	if cfg.MaxEditions < 0 {
		return nil, fmt.Errorf("ercot: MORA MaxEditions must not be negative, got %d", cfg.MaxEditions)
	}
	if cfg.DiscoveryURL == "" {
		cfg.DiscoveryURL = MORADiscoveryURL
	}
	if _, err := url.Parse(cfg.DiscoveryURL); err != nil {
		return nil, fmt.Errorf("ercot: MORA DiscoveryURL %q: %w", cfg.DiscoveryURL, err)
	}
	return &MORACrawler{cfg: cfg}, nil
}

// Name returns the registry key, "ercot.mora".
func (c *MORACrawler) Name() string { return MORASource }

// RobotsRestricted reports false: every endpoint this crawler touches is
// permitted by ERCOT's robots.txt (verified live 2026-08-08). The GIS
// crawler's method reports true; a registry that excludes robots-restricted
// sources from network runs keeps this one.
func (c *MORACrawler) RobotsRestricted() bool { return false }

// Seeds returns the single discovery job that starts a full crawl.
func (c *MORACrawler) Seeds() []core.Job {
	return []core.Job{moraJob(core.KindDiscover, 100, map[string]string{})}
}

// Handle executes one job, dispatching on job.Kind.
//
// Handle is idempotent: a repeated fetch of an already-stored artifact is a
// NotModified no-op, and a repeated parse emits records with identical
// RecordIDs and byte-identical batch objects that overwrite in place.
func (c *MORACrawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover, core.KindFetch, core.KindParse:
	default:
		return core.Result{}, fmt.Errorf("%w: %q", ErrUnknownJobKind, job.Kind)
	}
	if deps.Store == nil {
		return core.Result{}, errors.New("ercot: core.Deps is missing Store")
	}
	switch job.Kind {
	case core.KindDiscover:
		return c.moraDiscover(ctx, job, deps)
	case core.KindFetch:
		return c.moraFetch(ctx, job, deps)
	default: // core.KindParse
		return c.moraParse(ctx, job, deps)
	}
}

// moraDiscover fetches the Resource Adequacy page and emits one fetch job per
// edition whose bytes are not already captured.
//
// This is an ordinary robots-permitted GET — the contrast with
// (*Crawler).discoverArchive, which cannot run without an operator override,
// is the point of this source.
func (c *MORACrawler) moraDiscover(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	lg := log(deps).With("source", MORASource, "job", job.ID)
	if deps.HTTP == nil {
		return core.Result{}, errors.New("ercot: core.Deps is missing HTTP, required for MORA discovery")
	}

	resp, err := deps.HTTP.Do(ctx, core.Request{
		URL: c.cfg.DiscoveryURL,
		// Deliberately NOT setting AllowRobotsDisallowed: the default (false)
		// is the compliance posture, and it passes because /gridinfo/* is
		// robots-allowed. See the package comment at the top of this file.
		ConditionalKey: "ercot.mora:discovery",
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("ercot: MORA discovery page (%s): %w", c.cfg.DiscoveryURL, err)
	}

	editions, err := ParseMORADiscovery(resp.Body, c.cfg.DiscoveryURL)
	if err != nil {
		return core.Result{}, err
	}
	// One edition per outlook month: a mid-month revision replaces the listing
	// for its month, and the latest publication wins, mirroring Current().
	current := CurrentMORA(editions)

	since := c.cfg.SincePeriod
	if v := strings.TrimSpace(job.Params[ParamSincePeriod]); v != "" {
		p, err := ParsePeriod(v)
		if err != nil {
			return core.Result{}, err
		}
		since = p
	}
	selected := selectMORAEditions(current, since, paramInt(job, ParamLimit, c.cfg.MaxEditions))

	force := paramBool(job, ParamForce)
	var next []core.Job
	var skipped int
	for _, e := range selected {
		if !force {
			stored, key, err := c.storedMORAArtifact(ctx, deps, e)
			if err != nil {
				return core.Result{}, err
			}
			if stored {
				skipped++
				// The bytes are captured but the records may not be: a parse
				// that failed after a successful fetch must be recoverable
				// without re-hitting ERCOT.
				next = append(next, moraParseJob(e, key))
				continue
			}
		}
		next = append(next, moraFetchJob(e, force))
	}

	lg.Info("ercot.mora discovery complete",
		"listed", len(editions), "editions", len(current), "selected", len(selected),
		"already_stored", skipped, "jobs", len(next), "not_modified", resp.NotModified)

	return core.Result{
		NextJobs:    next,
		NotModified: resp.NotModified && skipped == len(selected),
		Notes: fmt.Sprintf("ercot.mora discover: %d links, %d editions after collapsing revisions, %d selected, %d already stored",
			len(editions), len(current), len(selected), skipped),
	}, nil
}

// selectMORAEditions applies the since-period and limit filters, keeping the
// newest N so a truncated crawl holds current data first.
func selectMORAEditions(eds []MORAEdition, since Period, limit int) []MORAEdition {
	out := eds
	if !since.IsZero() {
		filtered := make([]MORAEdition, 0, len(out))
		for _, e := range out {
			if !e.Period.Before(since) {
				filtered = append(filtered, e)
			}
		}
		out = filtered
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return append([]MORAEdition(nil), out...)
}

// storedMORAArtifact reports whether an edition's bytes are already captured,
// and under which key. The key is content-addressed so it cannot be computed
// without the bytes; instead the store is listed under the edition's
// publish-date prefix — a single-day listing — and matched on filename suffix.
func (c *MORACrawler) storedMORAArtifact(ctx context.Context, deps core.Deps, e MORAEdition) (bool, string, error) {
	prefix := moraArtifactDir(e)
	keys, err := deps.Store.List(ctx, prefix)
	if err != nil {
		return false, "", fmt.Errorf("ercot: list %q: %w", prefix, err)
	}
	wantSuffix := "-" + moraArtifactFilename(e)
	for _, k := range keys {
		if strings.HasPrefix(k, prefix) && strings.HasSuffix(k, wantSuffix) {
			return true, k, nil
		}
	}
	return false, "", nil
}

// moraFetch downloads one edition's workbook and stores its bytes verbatim.
// Nothing is parsed here: capturing raw bytes first is what makes a parser fix
// replayable against held bytes with no additional load on ERCOT.
func (c *MORACrawler) moraFetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	e, err := moraEditionFromParams(job)
	if err != nil {
		return core.Result{}, err
	}
	lg := log(deps).With("source", MORASource, "job", job.ID, "period", e.Period.String())

	force := paramBool(job, ParamForce)
	if !force {
		stored, key, err := c.storedMORAArtifact(ctx, deps, e)
		if err != nil {
			return core.Result{}, err
		}
		if stored {
			lg.Info("ercot.mora artifact already captured, skipping download", "key", key)
			return core.Result{
				ArtifactKeys: []string{key},
				NextJobs:     []core.Job{moraParseJob(e, key)},
				NotModified:  true,
				Notes:        "artifact already stored; re-queued parse only",
			}, nil
		}
	}

	if deps.HTTP == nil {
		return core.Result{}, errors.New("ercot: core.Deps is missing HTTP, required for a MORA fetch")
	}
	resp, err := deps.HTTP.Do(ctx, core.Request{
		URL: e.XLSXURL,
		// Robots enforcement stays at its default. If ERCOT ever moves the
		// artifacts behind a disallowed prefix the fetch layer refuses, and
		// that refusal is surfaced, not overridden.
		ConditionalKey: "ercot.mora:" + e.Period.String(),
	})
	if err != nil {
		if isRobotsDenial(err) {
			// Should be impossible while the live robots.txt stands (verified
			// 2026-08-08); if it happens, ERCOT changed its policy and this
			// source needs the same conversation the GIS report needed.
			return core.Result{}, fmt.Errorf("ercot: MORA download %s refused by robots policy — "+
				"ERCOT has changed robots.txt since 2026-08-08: %w", e.XLSXURL, err)
		}
		return core.Result{}, fmt.Errorf("ercot: MORA download %s: %w", e.XLSXURL, err)
	}
	body := resp.Body
	if len(body) == 0 {
		return core.Result{}, fmt.Errorf("ercot: MORA download %s produced an empty body", e.XLSXURL)
	}
	// An HTML error page served with 200 is a real ERCOT failure mode. Reject
	// it here rather than storing it: a stored non-artifact looks exactly like
	// a successful capture and fails later, in a parse job, for a reason that
	// looks like a parser bug.
	if !looksLikeXLSX(body) {
		return core.Result{}, fmt.Errorf("ercot: %s yielded %d bytes that are not an xlsx (zip) archive; "+
			"the first bytes were %q", e.XLSXURL, len(body), firstBytes(body, 64))
	}

	sum := contentSum(body)
	key := MORAArtifactKey(e, sum)
	fetchedAt := resp.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = now(deps)
	}
	sourceURL := resp.FinalURL
	if sourceURL == "" {
		sourceURL = e.XLSXURL
	}

	meta := map[string]string{
		MetaSourceURL:     sourceURL,
		MetaFetchedAt:     fetchedAt.UTC().Format(timeLayout),
		MetaPublishDate:   e.PublishDate.Format(timeLayout),
		MetaPeriod:        e.Period.String(),
		MetaPDFURL:        e.PDFURL,
		MetaContentSHA256: hex.EncodeToString(sum),
		MetaContentLength: strconv.Itoa(len(body)),
	}
	if err := deps.Store.Put(ctx, key, bytes.NewReader(body), meta); err != nil {
		return core.Result{}, fmt.Errorf("ercot: store MORA artifact %q: %w", key, err)
	}
	lg.Info("ercot.mora artifact captured", "key", key, "bytes", len(body), "sha256", meta[MetaContentSHA256])

	return core.Result{
		ArtifactKeys: []string{key},
		NextJobs:     []core.Job{moraParseJob(e, key)},
		NotModified:  resp.NotModified,
		Notes:        fmt.Sprintf("captured MORA %s (%d bytes)", e.Period, len(body)),
	}, nil
}

// MORAArtifactKey returns the object-store key an edition's bytes are stored
// under: raw/ercot/mora/{publish yyyy/mm/dd}/{sha256[:12]}-{filename}. The
// date path is the publish date so the key is identical on every replay, and
// the short content hash keeps a changed artifact for the same edition beside
// the original instead of silently replacing it — both properties inherited
// from [ArtifactKey].
func MORAArtifactKey(e MORAEdition, sum []byte) string {
	return moraArtifactDir(e) + shortSum(sum) + "-" + moraArtifactFilename(e)
}

// moraArtifactDir is the object-key directory for an edition.
func moraArtifactDir(e MORAEdition) string {
	return moraRawPrefix + e.PublishDate.Format("2006/01/02") + "/"
}

// moraArtifactFilename is the sanitised URL basename used as the key's
// filename component. The basename comes from a third-party page and lands in
// a filesystem path, so it is sanitised rather than trusted.
func moraArtifactFilename(e MORAEdition) string {
	name := path.Base(strings.TrimSuffix(urlPath(e.XLSXURL), "/"))
	name = unsafeKeyChars.ReplaceAllString(name, "_")
	name = strings.Trim(name, "._-")
	if name == "" {
		name = fmt.Sprintf("MORA_%s.xlsx", e.Period)
	}
	if len(name) > 160 {
		name = name[:160]
	}
	return name
}

// urlPath returns the path component of u, or u itself when it does not parse.
func urlPath(u string) string {
	parsed, err := url.Parse(u)
	if err != nil {
		return u
	}
	return parsed.Path
}

// moraJob builds a job with the deterministic ID contract shared by this
// package (see jobID).
func moraJob(kind core.JobKind, priority int, params map[string]string) core.Job {
	return core.Job{
		ID:       jobID(MORASource, kind, params),
		Source:   MORASource,
		Kind:     kind,
		Params:   params,
		Priority: priority,
	}
}

// moraFetchJob builds the fetch job for one edition. Newer outlook months get
// higher priority so a cold start produces current data first.
func moraFetchJob(e MORAEdition, force bool) core.Job {
	p := map[string]string{
		ParamXLSXURL:     e.XLSXURL,
		ParamPeriod:      e.Period.String(),
		ParamPublishDate: e.PublishDate.Format(timeLayout),
	}
	if e.PDFURL != "" {
		p[ParamPDFURL] = e.PDFURL
	}
	if force {
		p[ParamForce] = "true"
	}
	return moraJob(core.KindFetch, e.Period.Year*12+int(e.Period.Month), p)
}

// moraParseJob builds the parse job for a stored edition.
func moraParseJob(e MORAEdition, artifactKey string) core.Job {
	p := map[string]string{
		ParamArtifactKey: artifactKey,
		ParamPeriod:      e.Period.String(),
		ParamPublishDate: e.PublishDate.Format(timeLayout),
	}
	if e.PDFURL != "" {
		p[ParamPDFURL] = e.PDFURL
	}
	return moraJob(core.KindParse, 0, p)
}

// moraEditionFromParams reconstructs the edition a fetch job refers to.
func moraEditionFromParams(job core.Job) (MORAEdition, error) {
	xlsxURL, err := paramRequired(job, ParamXLSXURL)
	if err != nil {
		return MORAEdition{}, err
	}
	period, err := ParsePeriod(job.Params[ParamPeriod])
	if err != nil {
		return MORAEdition{}, err
	}
	if period.IsZero() {
		// Recover the outlook month from the filename so a hand-written job
		// needs only the URL.
		if p, ok := ParseMORAFilename(path.Base(urlPath(xlsxURL))); ok {
			period = p
		}
	}
	if period.IsZero() {
		return MORAEdition{}, fmt.Errorf("ercot: cannot determine the MORA outlook month (params %q=%q, %q=%q)",
			ParamXLSXURL, xlsxURL, ParamPeriod, job.Params[ParamPeriod])
	}
	pub, err := paramTime(job, ParamPublishDate)
	if err != nil {
		// Fall back to the publish date embedded in the /files/docs/ URL path.
		if fromURL, ok := publishDateFromURL(xlsxURL); ok {
			pub, err = fromURL, nil
		} else {
			return MORAEdition{}, err
		}
	}
	return MORAEdition{
		Period:      period,
		PublishDate: pub,
		XLSXURL:     xlsxURL,
		PDFURL:      job.Params[ParamPDFURL],
	}, nil
}

// publishDateFromURL extracts the /files/docs/{yyyy}/{mm}/{dd}/ publish date.
func publishDateFromURL(u string) (time.Time, bool) {
	m := moraDocPathRE.FindStringSubmatch(urlPath(u))
	if m == nil {
		return time.Time{}, false
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, ercotZone)
	// Round-trip check rejects impossible dates like month 13, which
	// time.Date would otherwise normalise into a different month.
	if t.Year() != y || int(t.Month()) != mo || t.Day() != d {
		return time.Time{}, false
	}
	return t, true
}
