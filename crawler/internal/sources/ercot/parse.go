package ercot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
	"github.com/matt/energy-crawler/internal/parse/xlsx"
)

// maxArtifactBytes bounds how much of a stored artifact is read into memory.
// The largest live edition is under 1 MB; the cap is generous but finite
// because the object store is not a trust boundary we control end to end.
const maxArtifactBytes = 64 << 20

// Column name aliases, one entry per logical field. The first spelling is the
// current one; later spellings are what earlier layouts used. See
// [table.Col].
var (
	colINR            = []string{"INR"}
	colProjectName    = []string{"Project Name"}
	colStudyPhase     = []string{"GIM Study Phase", "GINR Study Phase"}
	colEntity         = []string{"Interconnecting Entity"}
	colPOI            = []string{"POI Location"}
	colCounty         = []string{"County"}
	colZone           = []string{"CDR Reporting Zone"}
	colCOD            = []string{"Projected COD"}
	colFuel           = []string{"Fuel"}
	colTechnology     = []string{"Technology"}
	colCapacity       = []string{"Capacity (MW)"}
	colChangeInd      = []string{"Change indicators: Proj Name, MW Size, COD, SFS/NtP, FIS Request, Status Change INA-to-PLN", "Change indicators"}
	colSiteControl    = []string{"Approval Date for Submission of Proof of Site Control"}
	colScreenStart    = []string{"Screening Study Started"}
	colScreenComplete = []string{"Screening Study Complete"}
	colFISRequested   = []string{"FIS Requested"}
	colFISApproved    = []string{"FIS Approved"}
	colEconStudy      = []string{"Economic Study Required"}
	colIASigned       = []string{"IA Signed"}
	colFinSecurity    = []string{"Financial Security and Notice to Proceed Provided", "Financial Security Required to fund Dist. Upgrades", "Financial Security"}
	colAirPermit      = []string{"Air Permit"}
	colGHGPermit      = []string{"GHG Permit"}
	colWater          = []string{"Water Availability"}
	colPG691          = []string{"Meets Planning Guide Section 6.9(1) Requirements for Inclusion in Planning Models"}
	colPG69All        = []string{"Meets All Planning Guide Section 6.9 Requirements for Inclusion in Planning Models", "Meets Planning Guide Section 6.9 Requirements for Inclusion in Planning Models"}
	colPGQSA          = []string{"Meets Planning Guide QSA (Section 5.9) Prerequisites"}
	colConstStart     = []string{"Construction Start"}
	colConstEnd       = []string{"Construction End"}
	colEnergization   = []string{"Approved for Energization"}
	colSync           = []string{"Approved for Synchronization"}
	colComment        = []string{"Comment"}
	colModelReady     = []string{"Model Ready Date"}

	colSizeCategory = []string{"Size Category"}
	colMW           = []string{"MW **", "MW"}
	colInactiveDate = []string{"Inactive Date"}
	colCancelDate   = []string{"Cancel Date"}
	colApprovalDate = []string{"Approval Date *", "Approval Date"}
	colCommCategory = []string{"Commissioning Category"}
)

// parseSnapshot reads one stored edition and emits its project records.
//
// The artifact is read from the object store, never re-downloaded: that
// separation is what makes a parser fix replayable with zero additional load on
// ERCOT.
func (c *Crawler) parseSnapshot(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key, err := paramRequired(job, ParamArtifactKey)
	if err != nil {
		return core.Result{}, err
	}
	art, err := c.loadArtifact(ctx, deps, key)
	if err != nil {
		return core.Result{}, err
	}
	// Job params win over metadata where both exist: a hand-written replay job
	// is the operator being explicit.
	if v := job.Params[ParamPeriod]; v != "" {
		if p, err := ParsePeriod(v); err == nil && !p.IsZero() {
			art.Edition.Period = p
		}
	}
	if v := job.Params[ParamPublishDate]; v != "" {
		if t, err := time.Parse(timeLayout, v); err == nil {
			art.Edition.PublishDate = t
		}
	}
	if art.Edition.Period.IsZero() {
		return core.Result{}, fmt.Errorf("ercot: artifact %q has no report period in job params or object metadata", key)
	}
	if art.Edition.PublishDate.IsZero() {
		return core.Result{}, fmt.Errorf("ercot: artifact %q has no publish date in job params or object metadata", key)
	}

	lg := log(deps).With("source", Source, "job", job.ID, "key", key, "period", art.Edition.Period.String())

	wb, err := xlsx.OpenReader(bytes.NewReader(art.Body))
	if err != nil {
		return core.Result{}, fmt.Errorf("ercot: open artifact %q: %w", key, err)
	}
	defer func() { _ = wb.Close() }()

	res := core.Result{}
	var allKeys []string
	total := 0

	emit := func(dataset string, build func(w *records.BatchWriter, b records.Builder) (int, error)) error {
		b := records.Builder{
			Source:        EnvelopeSource,
			Dataset:       dataset,
			SourceURL:     art.SourceURL,
			ArtifactKey:   key,
			FetchedAt:     art.FetchedAt,
			SchemaVersion: SchemaVersion,
		}
		w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
			Source:  EnvelopeSource,
			Dataset: dataset,
			// The edition's PublishDate, not the fetch time: it is immutable,
			// identical on every replay, and puts a re-parse in the same dt=
			// partition rather than a new one.
			Partition: art.Edition.PublishDate,
			// PublishDate separates editions only for editions ERCOT published
			// individually. The whole pre-mid-2020 archive was uploaded in one
			// backfill under a single PublishDate, so on an archive crawl every
			// edition targets dt=2020-06-29 and only the artifact key tells them
			// apart.
			Discriminator: records.DiscriminatorFromKey(key),
			Meta: map[string]string{
				MetaPeriod:      art.Edition.Period.String(),
				MetaDocID:       art.Edition.DocID,
				MetaPublishDate: art.Edition.PublishDate.Format(timeLayout),
			},
		})
		if err != nil {
			return err
		}
		defer func() { _ = w.Close(ctx) }()
		n, err := build(w, b)
		if err != nil {
			return err
		}
		if err := w.Close(ctx); err != nil {
			return err
		}
		allKeys = append(allKeys, w.Keys()...)
		total += n
		lg.Debug("ercot dataset written", "dataset", dataset, "records", n, "parts", len(w.Keys()))
		return nil
	}

	layout := LayoutModern
	if _, err := resolveSheet(wb, []string{"Project Details - Large Gen"}); err != nil {
		layout = LayoutLegacy
	}
	info := EditionInfo{
		DocID:        art.Edition.DocID,
		Period:       art.Edition.Period.String(),
		PublishDate:  art.Edition.PublishDate,
		FriendlyName: art.Edition.FriendlyName,
		Revision:     art.Edition.Revision,
		Layout:       layout,
	}

	// Large Gen is mandatory: an edition without it is not a GIS report.
	if err := emit(DatasetLargeGen, func(w *records.BatchWriter, b records.Builder) (int, error) {
		return c.emitProjects(ctx, wb, largeGenSheets, info, w, b, lg)
	}); err != nil {
		return core.Result{}, err
	}

	// The remaining sheets are optional: the 2018 layout has no small-gen or
	// inactive sheet, and an edition can legitimately have no cancellations.
	optional := []struct {
		dataset string
		run     func(*records.BatchWriter, records.Builder) (int, error)
	}{
		{DatasetSmallGen, func(w *records.BatchWriter, b records.Builder) (int, error) {
			return c.emitProjects(ctx, wb, smallGenSheets, info, w, b, lg)
		}},
		{DatasetInactive, func(w *records.BatchWriter, b records.Builder) (int, error) {
			return c.emitStatus(ctx, wb, inactiveSheets, EventInactive, colInactiveDate, info, w, b, lg)
		}},
		{DatasetCancellation, func(w *records.BatchWriter, b records.Builder) (int, error) {
			return c.emitStatus(ctx, wb, cancellationSheets, EventCancelled, colCancelDate, info, w, b, lg)
		}},
		{DatasetCommissioning, func(w *records.BatchWriter, b records.Builder) (int, error) {
			return c.emitStatus(ctx, wb, commissioningSheet, EventCommissioning, colApprovalDate, info, w, b, lg)
		}},
	}
	for _, o := range optional {
		if err := emit(o.dataset, o.run); err != nil {
			if errors.Is(err, ErrSheetMissing) {
				lg.Info("ercot optional sheet absent from this edition", "dataset", o.dataset, "layout", layout)
				continue
			}
			return core.Result{}, err
		}
	}

	res.RecordKeys = allKeys
	res.RecordCount = total
	res.Notes = fmt.Sprintf("parsed %s (%s layout): %d records", art.Edition.FriendlyName, layout, total)

	// Queue the diff against the immediately preceding edition. Only the new
	// adjacent pair is diffed; the rest of the archive is untouched.
	if !c.cfg.DisableDiff && !paramBool(job, ParamNoDiff) {
		next, err := c.diffJobFor(ctx, deps, art.Edition, key)
		if err != nil {
			// A missing predecessor is normal for the oldest edition and must
			// not fail a successful parse.
			lg.Warn("ercot could not queue a diff job", "err", err)
		} else if next != nil {
			res.NextJobs = append(res.NextJobs, *next)
		}
	}

	lg.Info("ercot edition parsed", "layout", layout, "records", total, "parts", len(allKeys))
	return res, nil
}

// artifact is a stored edition plus the provenance recorded when it was
// captured.
type artifact struct {
	Key       string
	Body      []byte
	SourceURL string
	FetchedAt time.Time
	Edition   Edition
}

// loadArtifact reads a stored artifact and reconstructs its provenance from the
// metadata the fetch job wrote.
func (c *Crawler) loadArtifact(ctx context.Context, deps core.Deps, key string) (artifact, error) {
	rc, err := deps.Store.Get(ctx, key)
	if err != nil {
		return artifact{}, fmt.Errorf("ercot: read artifact %q: %w", key, err)
	}
	defer func() { _ = rc.Close() }()

	body, err := io.ReadAll(io.LimitReader(rc, maxArtifactBytes+1))
	if err != nil {
		return artifact{}, fmt.Errorf("ercot: read artifact %q: %w", key, err)
	}
	if int64(len(body)) > maxArtifactBytes {
		return artifact{}, fmt.Errorf("ercot: artifact %q exceeds the %d byte cap", key, int64(maxArtifactBytes))
	}
	if !looksLikeXLSX(body) {
		return artifact{}, fmt.Errorf("ercot: artifact %q is not an xlsx (zip) archive", key)
	}

	a := artifact{Key: key, Body: body}
	meta, err := deps.Store.Meta(ctx, key)
	if err != nil {
		// Metadata is provenance, not content. Losing it degrades the record
		// but the caller may still supply period and publish date by param.
		log(deps).Warn("ercot artifact metadata unavailable", "key", key, "err", err)
		meta = nil
	}
	a.SourceURL = meta[MetaSourceURL]
	if a.SourceURL == "" {
		a.SourceURL = ListURL
	}
	if v := meta[MetaFetchedAt]; v != "" {
		if t, err := time.Parse(timeLayout, v); err == nil {
			a.FetchedAt = t
		}
	}
	if a.FetchedAt.IsZero() {
		a.FetchedAt = now(deps)
	}
	a.Edition = Edition{
		DocID:           meta[MetaDocID],
		ConstructedName: meta[MetaConstructedName],
		FriendlyName:    meta[MetaFriendlyName],
		ReportTypeID:    meta[MetaReportTypeID],
	}
	if v := meta[MetaPublishDate]; v != "" {
		if t, err := time.Parse(timeLayout, v); err == nil {
			a.Edition.PublishDate = t
		}
	}
	if p, err := ParsePeriod(meta[MetaPeriod]); err == nil {
		a.Edition.Period = p
	}
	if _, rev, ok := parseFriendlyName(a.Edition.FriendlyName); ok {
		a.Edition.Revision = rev
	}
	return a, nil
}

// emitProjects parses a project-details sheet into ProjectRecords and writes
// one envelope per row.
func (c *Crawler) emitProjects(
	ctx context.Context, wb *xlsx.Workbook, aliases []string,
	info EditionInfo, w *records.BatchWriter, b records.Builder, lg core.Logger,
) (int, error) {
	ps, err := openProjectSheet(wb, aliases)
	if err != nil {
		return 0, err
	}
	n, skipped, err := ps.each(wb, info, func(rec ProjectRecord) error {
		// The natural key is (INR, edition period): this dataset is a monthly
		// time series, so one row per project per edition is the shape, and the
		// RecordID is stable across replays of the same edition.
		env, buildErr := b.Envelope([]string{rec.INR, rec.Edition.Period}, rec.Edition.PublishDate, rec)
		if buildErr != nil {
			return fmt.Errorf("ercot: build envelope for %s: %w", rec.INR, buildErr)
		}
		return w.Write(ctx, env)
	})
	if err != nil {
		return n, fmt.Errorf("ercot: %s %q: %w", ps.t.Sheet, aliases[0], err)
	}
	if skipped > 0 {
		lg.Debug("ercot rows skipped: not an INR", "sheet", ps.t.Sheet, "rows", skipped)
	}
	return n, nil
}

// emitStatus parses one of the three update sheets, which share a shape.
func (c *Crawler) emitStatus(
	ctx context.Context, wb *xlsx.Workbook, aliases []string, kind string, dateCol []string,
	info EditionInfo, w *records.BatchWriter, b records.Builder, lg core.Logger,
) (int, error) {
	t, err := openTable(wb, aliases)
	if err != nil {
		return 0, err
	}
	info.Sheet = t.Sheet

	inr, err := t.MustCol(colINR...)
	if err != nil {
		return 0, err
	}
	idx := func(aliases ...string) int {
		i, _ := t.Col(aliases...)
		return i
	}
	var (
		iName = idx(colProjectName...)
		iSize = idx(colSizeCategory...)
		iFuel = idx(colFuel...)
		iCty  = idx(colCounty...)
		iDate = idx(dateCol...)
		iMW   = idx(colMW...)
		iCat  = idx(colCommCategory...)
	)

	it, err := t.rows(wb)
	if err != nil {
		return 0, err
	}
	defer func() { _ = it.Close() }()

	n := 0
	for it.Next() {
		row := it.Row()
		id, ok := NormalizeINR(row.At(inr))
		if !ok {
			continue
		}
		info.RowNumber = it.RowNumber()
		mw, stated := parseCapacity(row.At(iMW))
		rec := StatusRecord{
			INR:            id,
			BaseINR:        baseINR(id),
			SplitSuffix:    splitSuffix(id),
			ProjectName:    at(row, iName),
			County:         at(row, iCty),
			SizeCategory:   at(row, iSize),
			Fuel:           at(row, iFuel),
			Category:       at(row, iCat),
			EventDate:      dateAt(row, iDate),
			EventKind:      kind,
			CapacityMW:     mw,
			CapacityStated: stated,
			Edition:        info,
		}
		rec.Class = ClassifyFuelText(rec.Fuel)

		env, err := b.Envelope([]string{id, info.Period, kind}, info.PublishDate, rec)
		if err != nil {
			return n, fmt.Errorf("ercot: build envelope for %s: %w", id, err)
		}
		if err := w.Write(ctx, env); err != nil {
			return n, err
		}
		n++
	}
	if err := it.Err(); err != nil {
		return n, fmt.Errorf("ercot: iterate %q: %w", t.Sheet, err)
	}
	return n, nil
}
