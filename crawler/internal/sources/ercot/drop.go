package ercot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// DefaultDropDir is where the crawler looks for manually downloaded editions.
const DefaultDropDir = "./drop/ercot"

// IngestMode selects where editions come from.
type IngestMode string

const (
	// IngestDrop reads editions from a local directory. This is the DEFAULT.
	//
	// ERCOT's robots.txt disallows both of this report's endpoints for every
	// user agent, so there is no compliant automated download path. The report
	// is monthly, and a person downloading one spreadsheet a month from
	// ERCOT's website in a browser is ordinary permitted use. Dropping that
	// file into a directory feeds it into exactly the same parse and diff
	// pipeline: only the acquisition leg differs.
	IngestDrop IngestMode = "drop"
	// IngestNetwork fetches from ERCOT's servlets. Requires
	// [Config.AllowRobotsDisallowed]; see [ErrRobotsRestricted].
	IngestNetwork IngestMode = "network"
)

// ErrRobotsRestricted reports that a network leg was attempted against a host
// whose robots.txt disallows it, without an explicit operator override.
//
// It is returned BEFORE any request is made, so the disallowed path is never
// contacted — not even to be refused downstream.
var ErrRobotsRestricted = errors.New("ercot: ERCOT robots.txt disallows this source's endpoints")

// RobotsRestricted reports that this source's endpoints are disallowed by the
// publisher's robots.txt.
//
// It is true unconditionally and is not a function of configuration: it
// describes ERCOT, not this crawler. https://www.ercot.com/robots.txt lists
// "Disallow: /misapp" and "Disallow: /misdownload" under "User-agent: *", and
// those two paths are the archive listing and the artifact download. The
// registry uses this to exclude the source from default network runs.
//
// The crawler is still fully useful when this is true: [IngestDrop] is the
// default and feeds the same pipeline.
func (c *Crawler) RobotsRestricted() bool { return true }

// SanctionedAutomationNote describes the gap between ERCOT's sanctioned
// automated-access route and the data this crawler needs. Exposed so a CLI can
// print it rather than restating it.
const SanctionedAutomationNote = "ERCOT's sanctioned automated-access route is its registered Public API " +
	"(apiexplorer.ercot.com), but that API exposes no GIS, interconnection-queue, CDR or MORA endpoints. " +
	"The sanctioned path and the path carrying this data are disjoint. Closing that gap is a business " +
	"action — a bulk-data request or written authorisation from ERCOT — not an engineering one."

// ingestMode resolves where this run takes editions from.
func (c *Crawler) ingestMode(job core.Job) IngestMode {
	if v := strings.TrimSpace(job.Params[ParamIngest]); v != "" {
		if IngestMode(v) == IngestNetwork {
			return IngestNetwork
		}
		return IngestDrop
	}
	if c.cfg.Mode != "" {
		return c.cfg.Mode
	}
	return IngestDrop
}

// requireNetworkAllowed refuses a network leg unless an operator has opted in.
func (c *Crawler) requireNetworkAllowed(what string) error {
	if c.cfg.AllowRobotsDisallowed {
		return nil
	}
	return fmt.Errorf("%w: refusing to %s.\n"+
		"  www.ercot.com/robots.txt disallows /misapp and /misdownload for User-agent: *, and those are\n"+
		"  this source's only two endpoints.\n"+
		"  Default path: download the monthly workbook in a browser and drop it in %s (ingest mode %q).\n"+
		"  %s",
		ErrRobotsRestricted, what, c.dropDir(), IngestDrop, SanctionedAutomationNote)
}

func (c *Crawler) dropDir() string {
	if c.cfg.DropDir != "" {
		return c.cfg.DropDir
	}
	return DefaultDropDir
}

// constructedNameRE matches ERCOT's archive filename, which a browser download
// preserves: RPT.{reportType}.{duns}.{yyyymmdd}.{hhmmssSSS}.{FriendlyName}.xlsx
var constructedNameRE = regexp.MustCompile(`^RPT\.(\d+)\.(\d+)\.(\d{8})\.(\d{6})(\d*)\.(.+)$`)

// EditionFromFilename derives an edition's identity from a dropped file.
//
// The report period comes from the FriendlyName, which is present in every
// naming convention ERCOT uses and is the only field the diff engine actually
// orders on.
//
// PublishDate is derived DETERMINISTICALLY, never from the file's modification
// time:
//
//  1. the timestamp embedded in an ERCOT ConstructedName, which a browser
//     download preserves verbatim and which is the true publication instant;
//  2. otherwise the first of the month following the report period.
//
// Using the modification time would be more precise for a fresh download and
// is deliberately rejected: the object key embeds the publish date, so a file
// that is re-copied or restored from backup would land under a second key and
// be ingested twice. Determinism is worth more here than a few days of
// precision, and (2) is a good estimate anyway — ERCOT published the April,
// May and June 2026 editions on the 1st of the following month.
func EditionFromFilename(name string) (Edition, bool) {
	base := filepath.Base(name)
	if !strings.EqualFold(filepath.Ext(base), ".xlsx") {
		return Edition{}, false
	}
	stem := strings.TrimSuffix(base, filepath.Ext(base))

	var (
		period   Period
		revision string
		friendly string
		pub      time.Time
		ok       bool
	)

	if m := constructedNameRE.FindStringSubmatch(base); m != nil {
		// m[6] is "{FriendlyName}.xlsx".
		fname := strings.TrimSuffix(m[6], filepath.Ext(m[6]))
		if period, revision, ok = parseFriendlyName(fname); ok {
			friendly = fname
			if t, err := time.ParseInLocation("20060102150405", m[3]+m[4], ercotZone); err == nil {
				pub = t
			}
		}
	}
	if !ok {
		// A plain browser download: "GIS_Report_July2026.xlsx".
		if period, revision, ok = parseFriendlyName(stem); ok {
			friendly = stem
		}
	}
	if !ok {
		// Last resort: any dot-separated segment that parses.
		for _, seg := range strings.Split(stem, ".") {
			if period, revision, ok = parseFriendlyName(seg); ok {
				friendly = seg
				break
			}
		}
	}
	if !ok {
		return Edition{}, false
	}

	if pub.IsZero() {
		// The first of the month after the one the report covers.
		pub = time.Date(period.Year, period.Month, 1, 12, 0, 0, 0, ercotZone).AddDate(0, 1, 0)
	}

	return Edition{
		DocID:           "",
		ConstructedName: base,
		FriendlyName:    friendly,
		PublishDate:     pub,
		Period:          period,
		Extension:       "xlsx",
		ReportTypeID:    ReportTypeID,
		Revision:        revision,
	}, true
}

// ercotZone is ERCOT's publication offset. A fixed zone is used rather than
// time.LoadLocation because a CGO_ENABLED=0 Lambda binary has no tzdata, and
// only the calendar date matters here.
var ercotZone = time.FixedZone("ERCOT", -5*60*60)

// discoverDrop enumerates editions in the local drop directory and emits one
// ingest job per edition not already captured.
//
// It is the default discovery path. Everything downstream — the object key
// layout, the parse jobs, the diff engine — is identical to the network path.
func (c *Crawler) discoverDrop(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	dir := c.dropDir()
	lg := log(deps).With("source", Source, "job", job.ID, "ingest", string(IngestDrop), "dir", dir)

	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// An absent drop directory is a configuration state, not a crash,
			// but it must be loud: it means this source produces nothing.
			return core.Result{}, fmt.Errorf(
				"ercot: drop directory %q does not exist, so there is nothing to ingest.\n"+
					"  Create it and put ERCOT GIS workbooks in it (download them from\n"+
					"  https://www.ercot.com/mp/data-products/data-product-details?id=NP3-233-CD in a browser).\n"+
					"  %w", dir, err)
		}
		return core.Result{}, fmt.Errorf("ercot: read drop directory %q: %w", dir, err)
	}

	type candidate struct {
		path string
		ed   Edition
	}
	var found []candidate
	var ignored []string
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		ed, ok := EditionFromFilename(ent.Name())
		if !ok {
			ignored = append(ignored, ent.Name())
			continue
		}
		if info, err := ent.Info(); err == nil {
			ed.ContentSize = info.Size()
		}
		found = append(found, candidate{path: filepath.Join(dir, ent.Name()), ed: ed})
	}
	if len(ignored) > 0 {
		lg.Warn("ercot drop files ignored: the filename carries no recognisable report month",
			"files", strings.Join(ignored, ", "),
			"hint", "expected a name containing e.g. GIS_Report_July2026")
	}
	if len(found) == 0 {
		return core.Result{}, fmt.Errorf(
			"%w (drop directory %q holds %d files, none of them a recognisable GIS edition)",
			ErrNoEditions, dir, len(entries))
	}

	// Collapse corrections: one edition per period, latest publication winning.
	eds := make([]Edition, 0, len(found))
	byName := make(map[string]string, len(found))
	for _, f := range found {
		eds = append(eds, f.ed)
		byName[f.ed.ConstructedName] = f.path
	}
	SortEditions(eds)
	current := Current(eds)

	force := paramBool(job, ParamForce)
	noDiff := c.cfg.DisableDiff || paramBool(job, ParamNoDiff)
	since := c.cfg.SincePeriod
	if v := strings.TrimSpace(job.Params[ParamSincePeriod]); v != "" {
		p, err := ParsePeriod(v)
		if err != nil {
			return core.Result{}, err
		}
		since = p
	}
	selected := selectEditions(current, since, paramInt(job, ParamLimit, c.cfg.MaxEditions))

	var next []core.Job
	var skipped int
	for _, e := range selected {
		if !force {
			stored, key, err := c.storedArtifact(ctx, deps, e)
			if err != nil {
				return core.Result{}, err
			}
			if stored {
				skipped++
				next = append(next, snapshotParseJob(e, key, noDiff))
				continue
			}
		}
		j := fetchJob(e, force)
		j.Params[ParamDropPath] = byName[e.ConstructedName]
		j.Params[ParamIngest] = string(IngestDrop)
		// The ID must reflect the added params.
		j.ID = jobID(Source, j.Kind, j.Params)
		next = append(next, j)
	}

	lg.Info("ercot drop discovery complete",
		"files", len(entries), "editions", len(current), "selected", len(selected),
		"already_stored", skipped, "jobs", len(next))

	return core.Result{
		NextJobs:    next,
		NotModified: skipped == len(selected),
		Notes: fmt.Sprintf("ercot.gis drop ingest from %s: %d editions, %d selected, %d already stored",
			dir, len(current), len(selected), skipped),
	}, nil
}

// readDropFile reads a dropped edition, refusing any path outside the
// configured drop directory.
//
// The path arrives in a job parameter, which is attacker-influenced in the
// general case (a queue message), so it is resolved and contained rather than
// trusted.
func (c *Crawler) readDropFile(path string) ([]byte, os.FileInfo, error) {
	dir := c.dropDir()
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("ercot: resolve drop directory %q: %w", dir, err)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, fmt.Errorf("ercot: resolve drop path %q: %w", path, err)
	}
	// Resolve symlinks on both sides before comparing, so a link inside the
	// drop directory cannot point outside it.
	if resolved, err := filepath.EvalSymlinks(absDir); err == nil {
		absDir = resolved
	}
	if resolved, err := filepath.EvalSymlinks(absPath); err == nil {
		absPath = resolved
	}
	rel, err := filepath.Rel(absDir, absPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, nil, fmt.Errorf("ercot: drop path %q resolves outside the drop directory %q", path, dir)
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return nil, nil, fmt.Errorf("ercot: stat drop file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("ercot: drop path %q is not a regular file", path)
	}
	if info.Size() > maxArtifactBytes {
		return nil, nil, fmt.Errorf("ercot: drop file %q is %d bytes, over the %d cap", path, info.Size(), int64(maxArtifactBytes))
	}
	body, err := os.ReadFile(absPath)
	if err != nil {
		return nil, nil, fmt.Errorf("ercot: read drop file: %w", err)
	}
	return body, info, nil
}
