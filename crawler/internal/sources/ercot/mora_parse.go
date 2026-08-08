package ercot

// Parsing for the MORA workbook. The layout below was established by
// downloading the live October 2026 edition (published 2026-08-07, 253,207
// bytes) and inspecting every sheet; facts recorded here are from that
// inspection unless noted.
//
// The workbook holds eight sheets:
//
//	CB_DATA_                        veryHidden Oracle Crystal Ball plug-in
//	                                residue (simulation session metadata and
//	                                an opaque encoded blob). Skipped.
//	Cover                           title, disclaimer, release schedule,
//	                                data-corrections box. Narrative; skipped.
//	Monthly Outlook                 narrative bullets + the deterministic
//	                                scenario's "Loads and Resources (MW)"
//	                                stack -> DatasetMORAOutlook.
//	Low Wind and BESS Risk Profile  a chart plus four narrative rows; the
//	                                data series lives only inside the chart
//	                                object. NOT PARSEABLE as cells; skipped.
//	Capacity by Resource Category   installed vs expected available MW per
//	                                category -> DatasetMORACapacity.
//	Resource Details                one row per registered unit
//	                                -> DatasetMORAResources.
//	PRRM Percentile Results         percentile tables from the Probabilistic
//	                                Reserve Risk Model -> DatasetMORAPRRM.
//	Background                      methodology prose. Skipped.
//
// # What is deliberately not extracted, and why
//
//   - The hour-by-hour CAFOR probability table the Monthly Outlook sheet
//     describes ("normal conditions / EEA risk / controlled-outage risk" per
//     hour) occupies rows 21-43 — and every one of those cells is EMPTY. The
//     table is present only as an embedded EMF image (xl/media/image2.emf).
//     There is nothing to parse; the probabilities exist as pixels.
//   - The Low Wind and BESS Risk Profile series (EEA probability vs wind
//     percentile) exists only as a chart object, same problem.
//   - Narrative text (Cover, Background, the Monthly Outlook bullets, the
//     "Notable Load and Resource Developments" list) is prose, not records.
//   - Sub-total rows ("... Total ...") on Resource Details and the visual
//     indentation hierarchy on Capacity by Resource Category (which is cell
//     STYLE indentation, not text, and therefore invisible to a cell-value
//     reader) — totals are derivable from the unit rows, and inventing a
//     parent/child lineage from styling would be a guess presented as fact.
//
// Everything else the workbook offers as cell data is emitted.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/records"
	"github.com/matt/energy-crawler/internal/parse/xlsx"
)

// MORA sheet names, as aliases so a cosmetic rename does not lose a dataset.
var (
	moraOutlookSheets  = []string{"Monthly Outlook"}
	moraCapacitySheets = []string{"Capacity by Resource Category"}
	moraResourceSheets = []string{"Resource Details"}
	moraPRRMSheets     = []string{"PRRM Percentile Results"}
)

// moraScanCols bounds positional cell scans. The widest live sheet (PRRM,
// 24 hourly columns + 2 label columns) uses 26; the bound stops a degenerate
// row from turning a scan quadratic.
const moraScanCols = 40

// Sections for [MORACapacityRecord.Section].
const (
	// MORASectionOperational covers resources ERCOT has approved for
	// commercial operations.
	MORASectionOperational = "operational"
	// MORASectionPlanned covers resources expected to reach commercial
	// operations by the outlook month.
	MORASectionPlanned = "planned"
	// MORASectionTotal is the workbook's own grand-total row, kept because it
	// is ERCOT's published headline number rather than something we derive.
	MORASectionTotal = "total"
)

// MORAEditionInfo identifies the publication a MORA record came from. It is
// embedded in every payload so a record can be traced to an edition without
// joining back to the envelope, mirroring [EditionInfo].
type MORAEditionInfo struct {
	// Period is the OUTLOOK month, YYYY-MM — the month the report assesses,
	// not the month it was published.
	Period string `json:"period"`
	// PublishDate is when ERCOT posted the edition, from the artifact URL's
	// /files/docs/{yyyy}/{mm}/{dd}/ path.
	PublishDate time.Time `json:"publish_date"`
	// XLSXURL is the workbook these records were parsed from.
	XLSXURL string `json:"xlsx_url,omitempty"`
	// PDFURL is the companion narrative PDF published beside the workbook.
	PDFURL string `json:"pdf_url,omitempty"`
	// Sheet is the worksheet the row came from.
	Sheet string `json:"sheet,omitempty"`
	// RowNumber is the 1-based worksheet row, for tracing a value back to the
	// published workbook.
	RowNumber int `json:"row_number,omitempty"`
}

// MORAOutlookRecord is one line of the deterministic scenario's "Loads and
// Resources (MW)" stack on the Monthly Outlook sheet: the peak-day load
// forecast, the generation resource stack, emergency resources, and the CAFOR
// (Capacity Available for Operating Reserves) margins.
//
// The stack's visual hierarchy is leading-space indentation in the label
// cells; labels are emitted trimmed, so consumers key on the label text
// (e.g. "Load Based on Average Weather [1]", "Total Available Resources
// (Normal Conditions)").
type MORAOutlookRecord struct {
	// Label is the line item's trimmed label, with ERCOT's footnote markers
	// ("[1]") left in place because they are part of the published text.
	Label string `json:"label"`
	// Occurrence disambiguates repeated labels within one edition, 1-based in
	// sheet order.
	Occurrence int `json:"occurrence"`
	// MW is the line's megawatt value for the highest-risk hour.
	MW float64 `json:"mw"`
	// HighestRiskHour is the hour the whole column describes, from the column
	// header, e.g. "8:00 p.m., CDT" — the hour ending with the highest reserve
	// shortage risk in the outlook month.
	HighestRiskHour string `json:"highest_risk_hour,omitempty"`
	// Edition identifies the publication this row came from.
	Edition MORAEditionInfo `json:"edition"`
}

// MORACapacityRecord is one category row of the Capacity by Resource Category
// sheet.
type MORACapacityRecord struct {
	// Section is which block of the sheet the row belongs to: operational,
	// planned, or the grand-total row. See the MORASection constants.
	Section string `json:"section"`
	// Category is the resource category label as published ("Thermal",
	// "Natural Gas", "Combined-cycle", "Coastal", ...). The sheet's visual
	// nesting is cell-style indentation and is not recoverable from cell text;
	// rows are emitted flat, in sheet order.
	Category string `json:"category"`
	// Occurrence disambiguates repeated category labels within one section
	// ("Other" appears under both Wind and Energy Storage), 1-based in sheet
	// order.
	Occurrence int `json:"occurrence"`
	// InstalledMW is the installed capacity rating.
	InstalledMW float64 `json:"installed_mw"`
	// InstalledStated distinguishes a genuine 0 from a blank cell.
	InstalledStated bool `json:"installed_stated"`
	// AvailableMW is the expected available capacity for the highest-risk
	// hour.
	AvailableMW float64 `json:"available_mw"`
	// AvailableStated distinguishes a genuine 0 from a blank cell.
	AvailableStated bool `json:"available_stated"`
	// HighestRiskHour is the hour the available-capacity column describes.
	HighestRiskHour string `json:"highest_risk_hour,omitempty"`
	// Edition identifies the publication this row came from.
	Edition MORAEditionInfo `json:"edition"`
}

// MORAResourceRecord is one unit row of the Resource Details sheet.
type MORAResourceRecord struct {
	// Section is the sheet's own section header above the row, verbatim, e.g.
	// "Operational Resources (Thermal)" or "Planned Wind Resources with
	// Executed SGIA, Financial Commitment, and Notice to Proceed". Verbatim
	// because ERCOT's section titles carry the qualification criteria and
	// normalising them would erase information.
	Section string `json:"section"`
	// UnitName is the unit's name, which for mothballed/retiring units carries
	// ERCOT's own parenthetical status note.
	UnitName string `json:"unit_name"`
	// INR is the interconnection request number. Populated for planned units
	// (which have no unit code yet) and joins this dataset to the GIS report's
	// project records.
	INR string `json:"inr,omitempty"`
	// UnitCode is ERCOT's resource code, populated for operational units.
	UnitCode string `json:"unit_code,omitempty"`
	// County is the Texas county.
	County string `json:"county,omitempty"`
	// Fuel is ERCOT's fuel code ("NUCLEAR", "GAS-CC", "WIND-P", ...).
	Fuel string `json:"fuel,omitempty"`
	// Zone is the CDR reporting zone.
	Zone string `json:"zone,omitempty"`
	// InServiceYear is the unit's in-service year, 0 when not published (the
	// DC ties carry none).
	InServiceYear int `json:"in_service_year,omitempty"`
	// InstalledMW is the installed capacity rating.
	InstalledMW float64 `json:"installed_mw"`
	// InstalledStated distinguishes a genuine 0 from a blank cell (planned
	// units frequently publish a blank installed rating and a 0 month rating).
	InstalledStated bool `json:"installed_stated"`
	// RatingMW is the outlook-month capacity rating (the "OCT. 2026 RATING
	// (MW)" column; the header name tracks the outlook month).
	RatingMW float64 `json:"rating_mw"`
	// RatingStated distinguishes a genuine 0 from a blank cell.
	RatingStated bool `json:"rating_stated"`
	// Occurrence disambiguates identically named rows within one section,
	// 1-based in sheet order.
	Occurrence int `json:"occurrence"`
	// Edition identifies the publication this row came from.
	Edition MORAEditionInfo `json:"edition"`
}

// MORAPRRMRecord is one percentile row of one table on the PRRM Percentile
// Results sheet. The October 2026 edition publishes four tables: gross demand
// by hour, solar generation by hour, wind generation by hour (24 hourly
// columns each) and unplanned thermal outages (one daily value), each with
// eleven percentile rows (0, 10%..100%).
type MORAPRRMRecord struct {
	// Metric is the table's own title, verbatim, e.g. "Wind Generation by
	// Hour, MW" — verbatim so a new table in a future edition is captured
	// without a code change.
	Metric string `json:"metric"`
	// Percentile is the row's percentile as an integer, 0-100. Per the sheet's
	// note, percentiles represent the percentage of outcomes ABOVE the value
	// for generation tables.
	Percentile int `json:"percentile"`
	// Hourly is true when Values holds 24 hourly entries (Values[i] is Hour
	// Ending i+1) and false when the table is daily (Values holds one entry).
	Hourly bool `json:"hourly"`
	// Values are the row's megawatt values in column order.
	Values []float64 `json:"values_mw"`
	// Edition identifies the publication this row came from.
	Edition MORAEditionInfo `json:"edition"`
}

// moraArtifact is a stored MORA edition plus the provenance recorded when it
// was captured.
type moraArtifact struct {
	Key       string
	Body      []byte
	SourceURL string
	FetchedAt time.Time
	Edition   MORAEdition
}

// moraLoadArtifact reads a stored artifact and reconstructs its provenance
// from the metadata the fetch job wrote.
func (c *MORACrawler) moraLoadArtifact(ctx context.Context, deps core.Deps, key string) (moraArtifact, error) {
	rc, err := deps.Store.Get(ctx, key)
	if err != nil {
		return moraArtifact{}, fmt.Errorf("ercot: read MORA artifact %q: %w", key, err)
	}
	defer func() { _ = rc.Close() }()

	body, err := io.ReadAll(io.LimitReader(rc, maxArtifactBytes+1))
	if err != nil {
		return moraArtifact{}, fmt.Errorf("ercot: read MORA artifact %q: %w", key, err)
	}
	if int64(len(body)) > maxArtifactBytes {
		return moraArtifact{}, fmt.Errorf("ercot: MORA artifact %q exceeds the %d byte cap", key, int64(maxArtifactBytes))
	}
	if !looksLikeXLSX(body) {
		return moraArtifact{}, fmt.Errorf("ercot: MORA artifact %q is not an xlsx (zip) archive", key)
	}

	a := moraArtifact{Key: key, Body: body}
	meta, err := deps.Store.Meta(ctx, key)
	if err != nil {
		// Metadata is provenance, not content: losing it degrades the record
		// but the job params may still supply what is missing.
		log(deps).Warn("ercot.mora artifact metadata unavailable", "key", key, "err", err)
		meta = nil
	}
	a.SourceURL = meta[MetaSourceURL]
	if v := meta[MetaFetchedAt]; v != "" {
		if t, err := time.Parse(timeLayout, v); err == nil {
			a.FetchedAt = t
		}
	}
	if a.FetchedAt.IsZero() {
		a.FetchedAt = now(deps)
	}
	if v := meta[MetaPublishDate]; v != "" {
		if t, err := time.Parse(timeLayout, v); err == nil {
			a.Edition.PublishDate = t
		}
	}
	if p, err := ParsePeriod(meta[MetaPeriod]); err == nil {
		a.Edition.Period = p
	}
	a.Edition.PDFURL = meta[MetaPDFURL]
	a.Edition.XLSXURL = a.SourceURL
	return a, nil
}

// moraParse reads one stored edition and emits its records. The artifact is
// read from the object store, never re-downloaded, so a parser fix replays
// with zero additional load on ERCOT.
func (c *MORACrawler) moraParse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key, err := paramRequired(job, ParamArtifactKey)
	if err != nil {
		return core.Result{}, err
	}
	art, err := c.moraLoadArtifact(ctx, deps, key)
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
	if v := job.Params[ParamPDFURL]; v != "" {
		art.Edition.PDFURL = v
	}
	if art.Edition.Period.IsZero() {
		return core.Result{}, fmt.Errorf("ercot: MORA artifact %q has no outlook month in job params or object metadata", key)
	}
	if art.Edition.PublishDate.IsZero() {
		return core.Result{}, fmt.Errorf("ercot: MORA artifact %q has no publish date in job params or object metadata", key)
	}
	if art.SourceURL == "" {
		// Every envelope must name a source URL. The discovery page is the
		// weakest true statement available when metadata was lost.
		art.SourceURL = MORADiscoveryURL
		art.Edition.XLSXURL = ""
	}

	lg := log(deps).With("source", MORASource, "job", job.ID, "key", key, "period", art.Edition.Period.String())

	wb, err := xlsx.OpenReader(bytes.NewReader(art.Body))
	if err != nil {
		return core.Result{}, fmt.Errorf("ercot: open MORA artifact %q: %w", key, err)
	}
	defer func() { _ = wb.Close() }()

	info := MORAEditionInfo{
		Period:      art.Edition.Period.String(),
		PublishDate: art.Edition.PublishDate,
		XLSXURL:     art.Edition.XLSXURL,
		PDFURL:      art.Edition.PDFURL,
	}

	var (
		allKeys []string
		total   int
	)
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
			// The edition's PublishDate, not the fetch time: immutable and
			// identical on every replay, so a re-parse overwrites its own
			// partition instead of creating a new one.
			Partition:     art.Edition.PublishDate,
			Discriminator: records.DiscriminatorFromKey(key),
			Meta: map[string]string{
				MetaPeriod:      info.Period,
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
		lg.Debug("ercot.mora dataset written", "dataset", dataset, "records", n, "parts", len(w.Keys()))
		return nil
	}

	// Every sheet is tolerated as absent individually — ERCOT has reshaped
	// this workbook before and one lost sheet must not lose the other three —
	// but a workbook yielding NO dataset at all is the wrong file, and that
	// must be an error rather than a silent empty success.
	datasets := []struct {
		dataset string
		run     func(*records.BatchWriter, records.Builder) (int, error)
	}{
		{DatasetMORAOutlook, func(w *records.BatchWriter, b records.Builder) (int, error) {
			return emitMORAOutlook(ctx, wb, info, w, b)
		}},
		{DatasetMORACapacity, func(w *records.BatchWriter, b records.Builder) (int, error) {
			return emitMORACapacity(ctx, wb, info, w, b)
		}},
		{DatasetMORAResources, func(w *records.BatchWriter, b records.Builder) (int, error) {
			return emitMORAResources(ctx, wb, info, w, b)
		}},
		{DatasetMORAPRRM, func(w *records.BatchWriter, b records.Builder) (int, error) {
			return emitMORAPRRM(ctx, wb, info, w, b)
		}},
	}
	emitted := 0
	for _, d := range datasets {
		if err := emit(d.dataset, d.run); err != nil {
			if errors.Is(err, ErrSheetMissing) || errors.Is(err, xlsx.ErrHeaderNotFound) {
				lg.Warn("ercot.mora sheet absent or reshaped; dataset skipped", "dataset", d.dataset, "err", err)
				continue
			}
			return core.Result{}, fmt.Errorf("ercot: MORA %s: %w", d.dataset, err)
		}
		emitted++
	}
	if emitted == 0 {
		return core.Result{}, fmt.Errorf("ercot: MORA artifact %q yielded none of the expected sheets (have: %s)",
			key, strings.Join(wb.Sheets(), ", "))
	}

	lg.Info("ercot.mora edition parsed", "records", total, "parts", len(allKeys), "datasets", emitted)
	return core.Result{
		RecordKeys:  allKeys,
		RecordCount: total,
		Notes:       fmt.Sprintf("parsed MORA %s: %d records across %d datasets", info.Period, total, emitted),
	}, nil
}

// hourEndingRE pulls the hour text out of the "Hour with the Highest Reserve
// Shortage Risk\n(Hour Ending 8:00 p.m., CDT)" header shared by the Monthly
// Outlook and Capacity by Resource Category sheets.
var hourEndingRE = regexp.MustCompile(`(?i)\(\s*hour\s+ending\s+([^)]+)\)`)

// hourFromHeader extracts "8:00 p.m., CDT" from a column header, or "".
func hourFromHeader(s string) string {
	m := hourEndingRE.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1])
}

// scanRow applies fn to each of the first moraScanCols cells of a row,
// stopping when fn returns true. Positional scanning is used because these
// sheets have no header row in the [xlsx.Workbook.Rows] sense — their tables
// float below narrative blocks.
func scanRow(row xlsx.Row, fn func(col int, v string) bool) {
	for i := 0; i < moraScanCols; i++ {
		if fn(i, row.At(i)) {
			return
		}
	}
}

// emitMORAOutlook parses the deterministic scenario's "Loads and Resources
// (MW)" stack.
//
// The table is located by its own caption cell rather than a row number: the
// narrative block above it grows and shrinks between editions (October 2026
// puts the caption on row 51). The value column is the one whose header names
// the highest-risk hour. A row is a line item when its label cell is non-empty
// and its value cell parses as a number; caption rows, sub-headings and the
// footnote block all fail that test and fall out naturally.
func emitMORAOutlook(
	ctx context.Context, wb *xlsx.Workbook, info MORAEditionInfo,
	w *records.BatchWriter, b records.Builder,
) (int, error) {
	sheet, err := resolveSheet(wb, moraOutlookSheets)
	if err != nil {
		return 0, err
	}
	info.Sheet = sheet

	it, err := wb.Rows(sheet, xlsx.WithHeaderRow(1))
	if err != nil {
		return 0, err
	}
	defer func() { _ = it.Close() }()

	const captionKey = "loads and resources (mw)"
	labelCol, valueCol := -1, -1
	hour := ""
	occurrence := map[string]int{}
	n := 0
	for it.Next() {
		row := it.Row()
		if labelCol < 0 {
			scanRow(row, func(col int, v string) bool {
				if field.Key(v) != captionKey {
					return false
				}
				labelCol = col
				// The value column is to the right on the same row, carrying
				// the highest-risk-hour header.
				scanRow(row, func(vc int, hv string) bool {
					if vc <= col {
						return false
					}
					if h := hourFromHeader(hv); h != "" {
						valueCol, hour = vc, h
						return true
					}
					return false
				})
				return true
			})
			continue
		}
		if valueCol < 0 {
			// A caption without a recognisable value column is a layout change;
			// surface it as a header-not-found so the caller logs and skips.
			return 0, fmt.Errorf("%w: %q has caption %q but no 'Hour Ending' value column on the same row",
				xlsx.ErrHeaderNotFound, sheet, captionKey)
		}
		label := row.At(labelCol)
		if label == "" {
			continue
		}
		vs := row.At(valueCol)
		if vs == "" {
			continue
		}
		mw, err := field.Float(vs)
		if err != nil {
			continue // guidance text sharing the column, not a line item
		}
		occurrence[label]++
		rec := MORAOutlookRecord{
			Label:           label,
			Occurrence:      occurrence[label],
			MW:              mw,
			HighestRiskHour: hour,
			Edition:         info,
		}
		rec.Edition.RowNumber = it.RowNumber()
		env, err := b.Envelope(
			[]string{info.Period, rec.Label, strconv.Itoa(rec.Occurrence)},
			info.PublishDate, rec)
		if err != nil {
			return n, err
		}
		if err := w.Write(ctx, env); err != nil {
			return n, err
		}
		n++
	}
	if err := it.Err(); err != nil {
		return n, err
	}
	if labelCol < 0 {
		return 0, fmt.Errorf("%w: no %q caption in %q", xlsx.ErrHeaderNotFound, captionKey, sheet)
	}
	return n, nil
}

// emitMORACapacity parses the Capacity by Resource Category sheet.
func emitMORACapacity(
	ctx context.Context, wb *xlsx.Workbook, info MORAEditionInfo,
	w *records.BatchWriter, b records.Builder,
) (int, error) {
	sheet, err := resolveSheet(wb, moraCapacitySheets)
	if err != nil {
		return 0, err
	}
	info.Sheet = sheet

	it, err := wb.Rows(sheet, xlsx.WithHeaderRow(1))
	if err != nil {
		return 0, err
	}
	defer func() { _ = it.Close() }()

	labelCol, installedCol, availableCol := -1, -1, -1
	hour := ""
	section := MORASectionOperational
	occurrence := map[string]int{}
	n := 0
	for it.Next() {
		row := it.Row()
		if installedCol < 0 {
			// Still hunting for the header row. The hour header sits on the
			// row above it, so collect it opportunistically as we pass.
			scanRow(row, func(col int, v string) bool {
				if h := hourFromHeader(v); h != "" && hour == "" {
					hour = h
				}
				k := field.Key(v)
				switch {
				case strings.HasPrefix(k, "installed capacity rating"):
					installedCol = col
				case strings.HasPrefix(k, "expected available capacity"):
					availableCol = col
				case strings.HasPrefix(k, "operational resources"):
					labelCol = col
				}
				return false
			})
			if installedCol >= 0 && labelCol < 0 {
				labelCol = installedCol - 1
			}
			continue
		}
		label := row.At(labelCol)
		if label == "" {
			continue
		}
		key := field.Key(label)
		if strings.HasPrefix(key, "notes") || strings.HasPrefix(label, "[") {
			break // the footnote block ends the table
		}
		installedS := row.At(installedCol)
		availableS := ""
		if availableCol >= 0 {
			availableS = row.At(availableCol)
		}
		switch {
		case strings.HasPrefix(key, "planned resources") && installedS == "" && availableS == "":
			section = MORASectionPlanned
			continue
		case strings.HasPrefix(key, "total resources"):
			section = MORASectionTotal
		case installedS == "" && availableS == "":
			continue // a stray sub-heading with no values
		}
		installed, ierr := field.Float(installedS)
		available, aerr := field.Float(availableS)
		if ierr != nil || aerr != nil {
			continue // not a data row (e.g. text sharing the column)
		}
		occKey := section + "\x1f" + label
		occurrence[occKey]++
		rec := MORACapacityRecord{
			Section:         section,
			Category:        label,
			Occurrence:      occurrence[occKey],
			InstalledMW:     installed,
			InstalledStated: installedS != "",
			AvailableMW:     available,
			AvailableStated: availableS != "",
			HighestRiskHour: hour,
			Edition:         info,
		}
		rec.Edition.RowNumber = it.RowNumber()
		env, err := b.Envelope(
			[]string{info.Period, rec.Section, rec.Category, strconv.Itoa(rec.Occurrence)},
			info.PublishDate, rec)
		if err != nil {
			return n, err
		}
		if err := w.Write(ctx, env); err != nil {
			return n, err
		}
		n++
	}
	if err := it.Err(); err != nil {
		return n, err
	}
	if installedCol < 0 {
		return 0, fmt.Errorf("%w: no 'Installed Capacity Rating' header in %q", xlsx.ErrHeaderNotFound, sheet)
	}
	return n, nil
}

// emitMORAResources parses the Resource Details sheet.
//
// Row classification, from the live layout: a unit row has a county, a unit
// code or an INR (operational units carry a code, planned units carry an INR,
// and the "Capacity Pending Retirement" pseudo-unit carries a code and
// nothing else). A row with a name but none of those is either a section
// header (no MW values — it becomes the Section of the rows below it) or a
// published sub-total (MW values present — skipped, because totals are
// derivable from the unit rows and would double-count on aggregation).
func emitMORAResources(
	ctx context.Context, wb *xlsx.Workbook, info MORAEditionInfo,
	w *records.BatchWriter, b records.Builder,
) (int, error) {
	sheet, err := resolveSheet(wb, moraResourceSheets)
	if err != nil {
		return 0, err
	}
	info.Sheet = sheet

	headerRow, err := wb.FindHeaderRow(sheet, "UNIT NAME")
	if err != nil {
		return 0, err
	}
	header, err := wb.Header(sheet, headerRow)
	if err != nil {
		return 0, err
	}
	colByPrefix := func(prefix string) int {
		for i, name := range header {
			if strings.HasPrefix(field.Key(name), prefix) {
				return i
			}
		}
		return -1
	}
	var (
		nameCol      = colByPrefix("unit name")
		inrCol       = colByPrefix("interconnection request number")
		codeCol      = colByPrefix("unit code")
		countyCol    = colByPrefix("county")
		fuelCol      = colByPrefix("fuel")
		zoneCol      = colByPrefix("zone")
		yearCol      = colByPrefix("in service year")
		installedCol = colByPrefix("installed capacity rating")
	)
	if nameCol < 0 || installedCol < 0 {
		return 0, fmt.Errorf("%w: %q header row %d lacks UNIT NAME / INSTALLED CAPACITY RATING (have: %s)",
			xlsx.ErrHeaderNotFound, sheet, headerRow, strings.Join(nonEmpty(header), ", "))
	}
	// The month-rating column's name embeds the outlook month ("OCT. 2026
	// RATING (MW)"), so it is found structurally: the rating column that is
	// not the installed-rating column.
	ratingCol := -1
	for i, name := range header {
		if i == installedCol {
			continue
		}
		if strings.Contains(field.Key(name), "rating") {
			ratingCol = i
			break
		}
	}
	if ratingCol < 0 {
		ratingCol = installedCol + 1
	}

	at := func(row xlsx.Row, i int) string {
		if i < 0 {
			return ""
		}
		return row.At(i)
	}

	it, err := wb.Rows(sheet, xlsx.WithHeaderRow(headerRow))
	if err != nil {
		return 0, err
	}
	defer func() { _ = it.Close() }()

	section := ""
	occurrence := map[string]int{}
	n := 0
	for it.Next() {
		row := it.Row()
		name := at(row, nameCol)
		if name == "" {
			continue // spacer rows carry only the sheet's running row counter
		}
		var (
			inr        = at(row, inrCol)
			code       = at(row, codeCol)
			county     = at(row, countyCol)
			installedS = at(row, installedCol)
			ratingS    = at(row, ratingCol)
		)
		if inr == "" && code == "" && county == "" {
			if installedS == "" && ratingS == "" {
				section = name // a section header
			}
			continue // a section header or a published sub-total
		}
		installed, ierr := field.Float(installedS)
		rating, rerr := field.Float(ratingS)
		if ierr != nil || rerr != nil {
			continue // a malformed row must not lose the sheet
		}
		year := 0
		if y, err := field.Int(at(row, yearCol)); err == nil {
			year = int(y)
		}
		occKey := section + "\x1f" + name + "\x1f" + code + "\x1f" + inr
		occurrence[occKey]++
		rec := MORAResourceRecord{
			Section:         section,
			UnitName:        name,
			INR:             inr,
			UnitCode:        code,
			County:          county,
			Fuel:            at(row, fuelCol),
			Zone:            at(row, zoneCol),
			InServiceYear:   year,
			InstalledMW:     installed,
			InstalledStated: installedS != "",
			RatingMW:        rating,
			RatingStated:    ratingS != "",
			Occurrence:      occurrence[occKey],
			Edition:         info,
		}
		rec.Edition.RowNumber = it.RowNumber()
		env, err := b.Envelope(
			[]string{info.Period, rec.Section, rec.UnitName, rec.UnitCode, rec.INR, strconv.Itoa(rec.Occurrence)},
			info.PublishDate, rec)
		if err != nil {
			return n, err
		}
		if err := w.Write(ctx, env); err != nil {
			return n, err
		}
		n++
	}
	return n, it.Err()
}

// moraPercentileRE matches a PRRM percentile row label: "0", "10%", ... "100%".
var moraPercentileRE = regexp.MustCompile(`^(\d{1,3})\s*%?$`)

// emitMORAPRRM parses the PRRM Percentile Results sheet.
//
// The sheet is a sequence of small tables, each introduced by a title in
// column A, followed by a "Percentiles" header row whose remaining cells are
// hour numbers (or a single metric name for the daily table), followed by one
// row per percentile. The scanner keys on that repeating shape rather than on
// the current four table titles, so an added or renamed table in a future
// edition is captured without a code change.
func emitMORAPRRM(
	ctx context.Context, wb *xlsx.Workbook, info MORAEditionInfo,
	w *records.BatchWriter, b records.Builder,
) (int, error) {
	sheet, err := resolveSheet(wb, moraPRRMSheets)
	if err != nil {
		return 0, err
	}
	info.Sheet = sheet

	it, err := wb.Rows(sheet, xlsx.WithHeaderRow(1))
	if err != nil {
		return 0, err
	}
	defer func() { _ = it.Close() }()

	var (
		metric    string
		inTable   bool
		percCol   = -1
		startCol  int
		width     int
		n         int
		skippedNo int
	)
	for it.Next() {
		row := it.Row()
		if title := row.At(0); title != "" {
			// A column-A cell starts a new block; the previous table (if any)
			// is finished. The sheet's own top title is overwritten by the
			// first real table title before any Percentiles row appears.
			metric = title
			inTable = false
			continue
		}
		// Find the "Percentiles" marker anywhere in the row: the live sheet
		// keeps it in column B but that is a formatting choice.
		if !inTable {
			scanRow(row, func(col int, v string) bool {
				if field.Key(v) != "percentiles" {
					return false
				}
				percCol, startCol = col, col+1
				width = 0
				for j := startCol; j < moraScanCols && row.At(j) != ""; j++ {
					width++
				}
				inTable = width > 0
				return true
			})
			continue
		}
		label := row.At(percCol)
		m := moraPercentileRE.FindStringSubmatch(label)
		if m == nil {
			inTable = false
			continue
		}
		pct, _ := strconv.Atoi(m[1])
		if pct > 100 {
			skippedNo++
			continue
		}
		values := make([]float64, 0, width)
		bad := false
		for j := startCol; j < startCol+width; j++ {
			v, err := field.Float(row.At(j))
			if err != nil {
				bad = true
				break
			}
			values = append(values, v)
		}
		if bad {
			skippedNo++
			continue
		}
		rec := MORAPRRMRecord{
			Metric:     metric,
			Percentile: pct,
			Hourly:     width > 1,
			Values:     values,
			Edition:    info,
		}
		rec.Edition.RowNumber = it.RowNumber()
		env, err := b.Envelope(
			[]string{info.Period, rec.Metric, strconv.Itoa(rec.Percentile)},
			info.PublishDate, rec)
		if err != nil {
			return n, err
		}
		if err := w.Write(ctx, env); err != nil {
			return n, err
		}
		n++
	}
	if err := it.Err(); err != nil {
		return n, err
	}
	if n == 0 {
		return 0, fmt.Errorf("%w: no percentile tables found in %q", xlsx.ErrHeaderNotFound, sheet)
	}
	return n, nil
}
