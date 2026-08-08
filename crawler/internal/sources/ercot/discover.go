package ercot

import (
	"context"
	"fmt"
	"strings"

	"github.com/matt/energy-crawler/internal/core"
)

// discover enumerates available editions and emits one ingest job per edition
// not already captured.
//
// It dispatches on the ingest mode: [IngestDrop] (the default) scans a local
// directory, [IngestNetwork] reads ERCOT's archive listing. Both produce the
// same jobs, so everything downstream is identical.
func (c *Crawler) discover(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	if c.ingestMode(job) == IngestNetwork {
		return c.discoverArchive(ctx, job, deps)
	}
	return c.discoverDrop(ctx, job, deps)
}

// discoverArchive fetches ERCOT's archive listing and emits one fetch job per
// GIS edition that is not already captured.
//
// It enumerates the whole archive, not just the newest edition. The archive is
// the history, and the history is what makes the diff engine produce a
// populated event stream on the very first run.
//
// This is the NETWORK path and is disabled by default: see [ErrRobotsRestricted].
func (c *Crawler) discoverArchive(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	lg := log(deps).With("source", Source, "job", job.ID, "ingest", string(IngestNetwork))

	if err := c.requireNetworkAllowed("read ERCOT's archive listing over the network"); err != nil {
		return core.Result{}, err
	}
	if deps.HTTP == nil {
		return core.Result{}, fmt.Errorf("ercot: core.Deps is missing HTTP, required for %q ingest", IngestNetwork)
	}

	resp, err := deps.HTTP.Do(ctx, core.Request{
		URL: c.cfg.ListURL,
		// A stable per-artifact key, not the URL: the URL is stable here, but
		// keying on a name keeps the validator meaningful if the endpoint
		// gains a parameter.
		ConditionalKey:        "ercot.gis:archive-listing",
		AllowRobotsDisallowed: c.cfg.AllowRobotsDisallowed,
	})
	if err != nil {
		return core.Result{}, c.wrapFetchErr("archive listing", c.cfg.ListURL, err)
	}

	editions, err := DecodeEditions(resp.Body)
	if err != nil {
		return core.Result{}, err
	}
	// Collapse corrections so each calendar month contributes one edition.
	current := Current(editions)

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
	limit := paramInt(job, ParamLimit, c.cfg.MaxEditions)

	selected := selectEditions(current, since, limit)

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
				// The bytes are already captured, but the records may not be:
				// a parse that failed after a successful fetch must be
				// recoverable without re-hitting ERCOT.
				next = append(next, snapshotParseJob(e, key, noDiff))
				continue
			}
		}
		j := fetchJob(e, force)
		j.Params[ParamIngest] = string(IngestNetwork)
		j.ID = jobID(Source, j.Kind, j.Params)
		next = append(next, j)
	}

	lg.Info("ercot discovery complete",
		"listed", len(editions),
		"editions", len(current),
		"selected", len(selected),
		"already_stored", skipped,
		"jobs", len(next),
		"not_modified", resp.NotModified,
	)

	return core.Result{
		NextJobs:    next,
		NotModified: resp.NotModified && skipped == len(selected),
		Notes: fmt.Sprintf("ercot.gis discover: %d archive entries, %d GIS editions after collapsing corrections, %d selected, %d already stored",
			len(editions), len(current), len(selected), skipped),
	}, nil
}

// selectEditions applies the since-period and limit filters.
//
// limit keeps the newest N, because a truncated crawl should hold current data
// rather than the oldest history.
func selectEditions(eds []Edition, since Period, limit int) []Edition {
	out := eds
	if !since.IsZero() {
		filtered := make([]Edition, 0, len(out))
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
	// Copy so callers cannot alias the input slice's backing array.
	return append([]Edition(nil), out...)
}

// storedArtifact reports whether an edition's bytes are already captured, and
// under which key.
//
// The key is content-addressed, so it cannot be computed without the bytes.
// Instead the store is listed under the edition's publish-date prefix — a
// single-day prefix, so this is a narrow listing rather than a scan of the
// whole archive — and matched on the ConstructedName suffix.
func (c *Crawler) storedArtifact(ctx context.Context, deps core.Deps, e Edition) (bool, string, error) {
	prefix := artifactDir(e)
	keys, err := deps.Store.List(ctx, prefix)
	if err != nil {
		return false, "", fmt.Errorf("ercot: list %q: %w", prefix, err)
	}
	wantName := "-" + artifactFilename(e)
	for _, k := range keys {
		if strings.HasPrefix(k, prefix) && strings.HasSuffix(k, wantName) {
			return true, k, nil
		}
	}
	return false, "", nil
}

// wrapFetchErr adds the source context a bare transport error lacks.
//
// A robots denial cannot reach here: requireNetworkAllowed refuses before any
// request is made, and network mode cannot even be configured without the
// override. If one ever does surface, it means the fetch layer disallowed a
// host we thought was permitted, so it is named explicitly.
func (c *Crawler) wrapFetchErr(what, url string, err error) error {
	if isRobotsDenial(err) {
		return fmt.Errorf("ercot: %s (%s): %w (see %w)", what, url, err, ErrRobotsRestricted)
	}
	return fmt.Errorf("ercot: %s (%s): %w", what, url, err)
}
