package ercot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
	"github.com/matt/energy-crawler/internal/parse/xlsx"
)

// editionRef identifies a stored edition without opening it: everything here is
// recovered from the object key alone, so finding an edition's predecessor
// costs one List and no Get.
type editionRef struct {
	// Key is the object-store key of the artifact.
	Key string
	// Period is the report month, parsed out of the FriendlyName embedded in
	// the ConstructedName.
	Period Period
	// PublishDate is the publication date to day resolution, from the key's
	// path segments. It is a tiebreaker between corrections of the same period,
	// never an authoritative timestamp — the exact value lives in the object's
	// metadata.
	PublishDate time.Time
	// Revision is the correction marker, if any.
	Revision string
}

// shortSumLen is the number of hex characters of the content hash in a key.
const shortSumLen = 12

// parseArtifactKey recovers an edition reference from an object key.
//
// The key is raw/ercot/gis/{yyyy}/{mm}/{dd}/{sha12}-{ConstructedName}, and
// ConstructedName embeds the FriendlyName, which is the only place the report's
// calendar month appears. Returns ok=false for anything that is not one of our
// artifact keys.
func parseArtifactKey(key string) (editionRef, bool) {
	if !strings.HasPrefix(key, rawPrefix) {
		return editionRef{}, false
	}
	rest := strings.TrimPrefix(key, rawPrefix)
	parts := strings.Split(rest, "/")
	if len(parts) != 4 {
		return editionRef{}, false
	}
	day, err := time.Parse("2006/01/02", strings.Join(parts[:3], "/"))
	if err != nil {
		return editionRef{}, false
	}
	name := parts[3]
	if len(name) <= shortSumLen+1 || name[shortSumLen] != '-' {
		return editionRef{}, false
	}
	name = name[shortSumLen+1:]

	// The FriendlyName is one of the dot-separated segments of the
	// ConstructedName. Try each; the first that parses as a GIS edition wins.
	for _, seg := range strings.Split(name, ".") {
		if p, rev, ok := parseFriendlyName(seg); ok {
			return editionRef{Key: key, Period: p, PublishDate: day, Revision: rev}, true
		}
	}
	// Fall back to the whole filename, which covers the synthesised name used
	// when ERCOT omits a ConstructedName.
	if p, rev, ok := parseFriendlyName(strings.TrimSuffix(name, ".xlsx")); ok {
		return editionRef{Key: key, Period: p, PublishDate: day, Revision: rev}, true
	}
	return editionRef{}, false
}

// ErrNoPredecessor reports that an edition has no earlier edition stored, which
// is the normal state of the oldest edition in the archive.
var ErrNoPredecessor = errors.New("ercot: no stored predecessor edition")

// diffJobFor builds the job that diffs an edition against its immediate stored
// predecessor.
//
// Only the one adjacent pair is produced. Adding a new edition therefore costs
// one diff, not a re-diff of the archive, which is what makes a monthly run
// cheap and a backfill linear.
func (c *Crawler) diffJobFor(ctx context.Context, deps core.Deps, e Edition, key string) (*core.Job, error) {
	keys, err := deps.Store.List(ctx, rawPrefix)
	if err != nil {
		return nil, fmt.Errorf("ercot: list %q: %w", rawPrefix, err)
	}
	refs := make([]editionRef, 0, len(keys))
	for _, k := range keys {
		if ref, ok := parseArtifactKey(k); ok {
			refs = append(refs, ref)
		}
	}
	// Collapse to one artifact per period, latest publication winning, so a
	// correction supersedes the edition it corrects rather than being diffed
	// against it.
	best := map[Period]editionRef{}
	for _, r := range refs {
		prev, seen := best[r.Period]
		if !seen || r.PublishDate.After(prev.PublishDate) ||
			(r.PublishDate.Equal(prev.PublishDate) && r.Key > prev.Key) {
			best[r.Period] = r
		}
	}

	var pred editionRef
	found := false
	for p, r := range best {
		if !p.Before(e.Period) {
			continue
		}
		if !found || pred.Period.Before(p) {
			pred, found = r, true
		}
	}
	if !found {
		return nil, fmt.Errorf("%w: %s is the oldest stored edition", ErrNoPredecessor, e.Period)
	}

	job := diffJob(
		editionRef{Key: pred.Key, Period: pred.Period, PublishDate: pred.PublishDate},
		editionRef{Key: key, Period: e.Period, PublishDate: e.PublishDate},
	)
	return &job, nil
}

// parseDiff compares two stored editions and emits change records.
//
// Both artifacts are re-read from the object store rather than from a
// precomputed index. That keeps the diff a pure function of bytes we already
// hold: it needs no extra state, it is safe to re-run, and a parser fix
// automatically corrects the change history on replay.
func (c *Crawler) parseDiff(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	fromKey, err := paramRequired(job, ParamFromKey)
	if err != nil {
		return core.Result{}, err
	}
	toKey, err := paramRequired(job, ParamToKey)
	if err != nil {
		return core.Result{}, err
	}
	if fromKey == toKey {
		return core.Result{}, fmt.Errorf("ercot: diff job compares %q with itself", fromKey)
	}

	fromArt, err := c.loadArtifact(ctx, deps, fromKey)
	if err != nil {
		return core.Result{}, err
	}
	toArt, err := c.loadArtifact(ctx, deps, toKey)
	if err != nil {
		return core.Result{}, err
	}
	// Object metadata is authoritative; job params are the fallback for an
	// artifact stored before metadata existed or by a hand-written job.
	fromPeriod, fromPub := editionIdentity(fromArt, job, ParamFromPeriod, ParamFromPublishDate)
	toPeriod, toPub := editionIdentity(toArt, job, ParamToPeriod, ParamToPublishDate)

	if fromPeriod.IsZero() || toPeriod.IsZero() {
		return core.Result{}, fmt.Errorf("ercot: diff needs both report periods (from=%q to=%q)",
			fromPeriod, toPeriod)
	}
	if !fromPeriod.Before(toPeriod) {
		return core.Result{}, fmt.Errorf("ercot: diff expects the older edition first, got from=%s to=%s",
			fromPeriod, toPeriod)
	}
	if toPub.IsZero() {
		return core.Result{}, fmt.Errorf("ercot: diff needs the newer edition's publish date for ObservedAt")
	}

	lg := log(deps).With("source", Source, "job", job.ID, "from", fromPeriod.String(), "to", toPeriod.String())

	fromWB, err := xlsx.OpenReader(bytes.NewReader(fromArt.Body))
	if err != nil {
		return core.Result{}, fmt.Errorf("ercot: open %q: %w", fromKey, err)
	}
	defer func() { _ = fromWB.Close() }()
	toWB, err := xlsx.OpenReader(bytes.NewReader(toArt.Body))
	if err != nil {
		return core.Result{}, fmt.Errorf("ercot: open %q: %w", toKey, err)
	}
	defer func() { _ = toWB.Close() }()

	b := records.Builder{
		Source:      EnvelopeSource,
		Dataset:     DatasetChange,
		SourceURL:   toArt.SourceURL,
		ArtifactKey: toKey,
		FetchedAt:   toArt.FetchedAt,
		// The change schema is versioned independently of the snapshot schema.
		SchemaVersion: SchemaVersion,
	}
	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source:    EnvelopeSource,
		Dataset:   DatasetChange,
		Partition: toPub,
		// Every edition published before mid-2020 shares one PublishDate (see
		// edition.go), so an archive backfill points every diff at the same
		// partition; the newer edition's artifact key separates them.
		Discriminator: records.DiscriminatorFromKey(toKey),
		Meta: map[string]string{
			MetaPeriod:      toPeriod.String(),
			"from_period":   fromPeriod.String(),
			MetaPublishDate: toPub.Format(timeLayout),
		},
	})
	if err != nil {
		return core.Result{}, err
	}
	defer func() { _ = w.Close(ctx) }()

	total := 0
	byClass := map[ChangeClass]int{}
	// Large and small generators are diffed separately: a project that moves
	// between the two sheets should read as vanished from one and appeared on
	// the other, which is the truth, rather than as a silent no-change.
	for _, ds := range []struct {
		dataset string
		aliases []string
	}{
		{DatasetLargeGen, largeGenSheets},
		{DatasetSmallGen, smallGenSheets},
	} {
		fromSnap, err := snapshotOf(fromWB, ds.aliases, ds.dataset, fromPeriod, fromPub)
		if err != nil {
			if errors.Is(err, ErrSheetMissing) {
				lg.Info("ercot diff: sheet absent on the older edition", "dataset", ds.dataset)
				continue
			}
			return core.Result{}, err
		}
		toSnap, err := snapshotOf(toWB, ds.aliases, ds.dataset, toPeriod, toPub)
		if err != nil {
			if errors.Is(err, ErrSheetMissing) {
				lg.Info("ercot diff: sheet absent on the newer edition", "dataset", ds.dataset)
				continue
			}
			return core.Result{}, err
		}

		changes := Diff(fromSnap, toSnap)
		for _, ch := range changes {
			byClass[ch.Class]++
			env, err := b.Envelope(changeNaturalKey(ch), toPub, ch)
			if err != nil {
				return core.Result{}, fmt.Errorf("ercot: build change envelope: %w", err)
			}
			if err := w.Write(ctx, env); err != nil {
				return core.Result{}, err
			}
			total++
		}
		lg.Debug("ercot diff sheet complete", "dataset", ds.dataset,
			"from_rows", len(fromSnap.Projects), "to_rows", len(toSnap.Projects), "changes", len(changes))
	}

	if err := w.Close(ctx); err != nil {
		return core.Result{}, err
	}

	lg.Info("ercot diff complete", "changes", total, "by_class", formatClassCounts(byClass))
	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: total,
		NotModified: total == 0,
		Notes: fmt.Sprintf("ercot.gis.change %s -> %s: %d changes (%s)",
			fromPeriod, toPeriod, total, formatClassCounts(byClass)),
	}, nil
}

// snapshotOf reads one sheet of a workbook into a diffable snapshot.
func snapshotOf(wb *xlsx.Workbook, aliases []string, dataset string, period Period, pub time.Time) (EditionSnapshot, error) {
	ps, err := openProjectSheet(wb, aliases)
	if err != nil {
		return EditionSnapshot{}, err
	}
	snap := EditionSnapshot{
		Period:      period,
		PublishDate: pub,
		Projects:    make(map[string]ProjectRecord, 2048),
		Dataset:     dataset,
	}
	info := EditionInfo{Period: period.String(), PublishDate: pub}
	if _, _, err := ps.each(wb, info, func(rec ProjectRecord) error {
		// A duplicate INR within one edition has never been observed (all
		// 1,797 rows are distinct); if one appears, the last row wins and the
		// snapshot stays well defined rather than panicking.
		snap.Projects[rec.INR] = rec
		return nil
	}); err != nil {
		return EditionSnapshot{}, err
	}
	return snap, nil
}

// editionIdentity resolves an artifact's period and publish date, preferring
// the object metadata written at capture time over the job parameters.
func editionIdentity(a artifact, job core.Job, periodParam, pubParam string) (Period, time.Time) {
	period := a.Edition.Period
	pub := a.Edition.PublishDate
	if period.IsZero() {
		if p, err := ParsePeriod(job.Params[periodParam]); err == nil {
			period = p
		}
	}
	if pub.IsZero() {
		if t, err := time.Parse(timeLayout, job.Params[pubParam]); err == nil {
			pub = t
		}
	}
	return period, pub
}

// formatClassCounts renders a change-class histogram in a stable order.
func formatClassCounts(m map[ChangeClass]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, string(k))
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[ChangeClass(k)]))
	}
	return strings.Join(parts, " ")
}
