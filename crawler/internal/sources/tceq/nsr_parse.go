package tceq

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/delimited"
	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// NSRColumns are the twenty columns the NSR text export emits, in the order it
// emits them. They are the contract this parser is written against; any
// deviation is reported as [SchemaDriftError] rather than absorbed.
var NSRColumns = []string{
	"Program Area",
	"Permit Number",
	"Permit Type",
	"Permit Status",
	"Project Number",
	"Customer Name",
	"Legal Name",
	"CN Number",
	"Project type",
	"TCEQ Received Date",
	"Project Complete Date",
	"Renewal Date",
	"Project Status",
	"Project Name",
	"Regulated Entity",
	"Physical Location",
	"Region Name",
	"County Name",
	"Near City Name",
	"Rules",
}

// Column name constants for the fields other code keys on. Using them keeps a
// rename to one place and keeps [ExtractRN] honest about which column it
// prefers.
const (
	ColPermitNumber  = "Permit Number"
	ColProjectNumber = "Project Number"
	ColCNNumber      = "CN Number"
	ColRegulatedEnt  = "Regulated Entity"
	ColReceivedDate  = "TCEQ Received Date"
	ColCompleteDate  = "Project Complete Date"
	ColRenewalDate   = "Renewal Date"
	ColProjectStatus = "Project Status"
	ColPermitStatus  = "Permit Status"
	ColProjectName   = "Project Name"
	ColCustomerName  = "Customer Name"
	ColLegalName     = "Legal Name"
	ColProjectType   = "Project type"
	ColPermitType    = "Permit Type"
	ColProgramArea   = "Program Area"
	ColPhysicalLoc   = "Physical Location"
	ColRegionName    = "Region Name"
	ColCountyName    = "County Name"
	ColNearCityName  = "Near City Name"
	ColRules         = "Rules"
)

// ErrSchemaDrift is wrapped by every [SchemaDriftError]. These are undocumented
// government exports; a column rename is a question of when, not whether, and
// the failure mode to avoid is emitting a full run of records whose fields are
// all empty because a lookup silently missed.
var ErrSchemaDrift = errors.New("tceq: response schema drift")

// SchemaDriftError reports that a response no longer matches the expected
// schema. It names both what is missing and what turned up unexpectedly,
// because the two together usually identify the rename.
type SchemaDriftError struct {
	// Dataset is which feed drifted.
	Dataset string
	// Missing are expected fields that were absent.
	Missing []string
	// Unexpected are fields present that the parser does not know about. They
	// are informational — a new column is not itself a failure — but they are
	// the fastest route to identifying a rename.
	Unexpected []string
}

// Error implements the error interface.
func (e *SchemaDriftError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%v: %s", ErrSchemaDrift, e.Dataset)
	if len(e.Missing) > 0 {
		fmt.Fprintf(&b, ": missing %s", strings.Join(e.Missing, ", "))
	}
	if len(e.Unexpected) > 0 {
		fmt.Fprintf(&b, "; unexpected %s", strings.Join(e.Unexpected, ", "))
	}
	return b.String()
}

// Unwrap makes errors.Is(err, ErrSchemaDrift) match.
func (e *SchemaDriftError) Unwrap() error { return ErrSchemaDrift }

// NSRApplication is one row of the NSR export.
//
// Every column is preserved verbatim as a string except the three dates, which
// are converted so that the "1-1-1900" null sentinel becomes the zero time
// rather than a real-looking 1900 date. RN and UnitID are derived, not columns.
//
// Note what the feed does NOT contain, because a downstream consumer will
// assume otherwise: no latitude or longitude, no capacity in MW, no emissions
// tonnage and no contact details. Coordinates come from
// [PermitSearchRecord] via [Join].
type NSRApplication struct {
	ProgramArea   string `json:"program_area"`
	PermitNumber  string `json:"permit_number"`
	PermitType    string `json:"permit_type"`
	PermitStatus  string `json:"permit_status"`
	ProjectNumber string `json:"project_number"`
	CustomerName  string `json:"customer_name"`
	LegalName     string `json:"legal_name"`
	// CNNumber is the TCEQ Customer Number (the corporate entity).
	CNNumber string `json:"cn_number"`
	// ProjectType is INITIAL, AMEND, RENEWAL, REVISION or CHANGE OF OWNERSHIP,
	// among 26 observed values.
	ProjectType string `json:"project_type"`
	// ReceivedDate is the TCEQ Received Date — when the application arrived.
	// This is the date to use for stage tracking. Do not confuse it with
	// [PermitSearchRecord.AffiliationBeginDate].
	ReceivedDate time.Time `json:"received_date"`
	// CompleteDate is zero while a project is still under review.
	CompleteDate time.Time `json:"complete_date"`
	// RenewalDate is zero for anything that is not a renewal.
	RenewalDate     time.Time `json:"renewal_date"`
	ProjectStatus   string    `json:"project_status"`
	ProjectName     string    `json:"project_name"`
	RegulatedEntity string    `json:"regulated_entity"`
	PhysicalLoc     string    `json:"physical_location"`
	RegionName      string    `json:"region_name"`
	CountyName      string    `json:"county_name"`
	NearCityName    string    `json:"near_city_name"`
	Rules           string    `json:"rules"`

	// RN is the Regulated Entity number, the site-level key that joins to
	// [PermitSearchRecord.RegNumber]. Empty when the export carried a name in
	// the Regulated Entity column instead of an RN; see [ExtractRN].
	RN string `json:"rn"`
	// UnitID is the unit_id filter this row was retrieved under. It is not a
	// column in the export — it is recorded so a record can name the query that
	// selected it.
	UnitID string `json:"unit_id"`
	// SourceLine is the 1-based line in the export, for tracing a bad row back
	// to the captured artifact while parsing.
	//
	// It is deliberately excluded from the JSON payload, and therefore from
	// ContentHash. The export is sorted by received date descending, so one new
	// filing shifts the line number of every row beneath it. Hashing a
	// position-dependent value would report the entire dataset as changed on
	// every run in which anything at all was filed, which destroys the
	// change-detection that makes a re-parse of an unchanged artifact a cheap
	// no-op. There is a regression test for this.
	SourceLine int `json:"-"`
}

// NaturalKey returns the key parts that identify this application.
//
// Permit Number alone is not unique: a site routinely holds a registration, a
// PSD permit and a GHG PSD permit at once, and an amendment reuses the permit
// number of the thing it amends. Project Number distinguishes the application
// from the permit, and CN Number distinguishes two customers who somehow share
// both. The RN is deliberately excluded — it is missing on some rows, and a key
// that is sometimes empty is a key that sometimes collides.
func (a NSRApplication) NaturalKey() []string {
	return []string{a.PermitNumber, a.ProjectNumber, a.CNNumber}
}

// rnPattern matches a TCEQ Regulated Entity number: "RN" followed by at least
// nine digits. Live values are eleven characters ("RN112225438"); the lower
// bound is loose enough to survive a shorter historical form.
var rnPattern = regexp.MustCompile(`\bRN\d{9,}\b`)

// ExtractRN returns the Regulated Entity number for a row.
//
// The "Regulated Entity" column is the intended home for it, and is checked
// first. But that column carries a plain facility name on some rows ("AEP
// PIRKEY POWER PLANT"), so when it does not look like an RN every other column
// is scanned for an RN-shaped token before giving up. Columns are scanned in
// [NSRColumns] order, then any remaining columns in sorted order, so the result
// does not depend on Go's map iteration order — an unstable RN would produce an
// unstable join.
//
// Returns "" when the row carries no RN at all, which is a real and expected
// outcome, not an error.
func ExtractRN(row map[string]string) string {
	if v := rnPattern.FindString(strings.ToUpper(field.Norm(row[ColRegulatedEnt]))); v != "" {
		return v
	}
	seen := make(map[string]bool, len(NSRColumns))
	for _, col := range NSRColumns {
		seen[col] = true
		if col == ColRegulatedEnt {
			continue
		}
		if v := rnPattern.FindString(strings.ToUpper(field.Norm(row[col]))); v != "" {
			return v
		}
	}
	rest := make([]string, 0, len(row))
	for col := range row {
		if !seen[col] {
			rest = append(rest, col)
		}
	}
	sort.Strings(rest)
	for _, col := range rest {
		if v := rnPattern.FindString(strings.ToUpper(field.Norm(row[col]))); v != "" {
			return v
		}
	}
	return ""
}

// NSRParseOptions carries everything [ParseNSR] needs that is not the bytes.
type NSRParseOptions struct {
	// Store receives the emitted record batches.
	Store records.ObjectPutter
	// Log receives per-row warnings. Required; use a no-op logger to silence.
	Log core.Logger
	// SourceURL and ArtifactKey are stamped on every envelope as provenance.
	SourceURL, ArtifactKey string
	// FetchedAt is both the provenance timestamp and the dt= partition. It must
	// be the artifact's fetch time, not the parse time, so that a replay lands
	// in the same partition.
	FetchedAt time.Time
	// UnitID is recorded on every row.
	UnitID string
	// SchemaVersion is stamped on every envelope. Zero means 1.
	SchemaVersion int
}

// ParseNSR decodes a pipe-delimited NSR export into records and writes them
// through a [records.BatchWriter].
//
// The header must contain every column in [NSRColumns]; a missing column yields
// a [SchemaDriftError] and no records at all. Extra columns are reported in the
// error's Unexpected list when drift is detected but do not by themselves fail
// the parse — a publisher adding a column is not a reason to drop a run.
//
// Ragged rows are tolerated (the export truncates on timeout) and surfaced as
// warnings on Result.Notes and through Log, never dropped silently.
func ParseNSR(ctx context.Context, body []byte, opt NSRParseOptions) (core.Result, error) {
	if opt.Log == nil {
		opt.Log = nopLogger{}
	}
	if cfErr := detectColdFusionError(opt.SourceURL, body); cfErr != nil {
		return core.Result{}, cfErr
	}

	rd, err := delimited.NewPipeReader(bytes.NewReader(body))
	if err != nil {
		return core.Result{}, fmt.Errorf("tceq: %s: %w", NSRDataset, err)
	}
	if err := checkNSRHeader(rd.Header()); err != nil {
		return core.Result{}, err
	}

	b := records.Builder{
		Source:        Source,
		Dataset:       NSRDataset,
		SourceURL:     opt.SourceURL,
		ArtifactKey:   opt.ArtifactKey,
		FetchedAt:     opt.FetchedAt,
		SchemaVersion: opt.SchemaVersion,
	}
	w, err := records.NewBatchWriter(opt.Store, records.BatchConfig{
		Source:    Source,
		Dataset:   NSRDataset,
		Partition: opt.FetchedAt,
		// One parse job per unit ID, and one per window on a date-range
		// backfill, all sharing the fetch date's partition.
		Discriminator: records.DiscriminatorFromKey(opt.ArtifactKey),
		Meta:          map[string]string{MetaUnitID: opt.UnitID, MetaSourceURL: opt.SourceURL},
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("tceq: %s: %w", NSRDataset, err)
	}
	defer func() { _ = w.Close(ctx) }()

	var withRN int
	for rd.Next() {
		rec := rd.Record()
		app, err := nsrRow(rec, opt.UnitID)
		if err != nil {
			// A single unparseable cell must not cost the other 2,000 rows.
			opt.Log.Warn("tceq nsr: row conversion", "line", rec.Line(), "err", err)
		}
		if app.RN != "" {
			withRN++
		}
		env, err := b.Envelope(app.NaturalKey(), app.ReceivedDate, app)
		if err != nil {
			return core.Result{}, fmt.Errorf("tceq: %s: line %d: %w", NSRDataset, rec.Line(), err)
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, fmt.Errorf("tceq: %s: line %d: %w", NSRDataset, rec.Line(), err)
		}
	}
	if err := rd.Err(); err != nil {
		return core.Result{}, fmt.Errorf("tceq: %s: read: %w", NSRDataset, err)
	}
	for _, warn := range rd.Warnings() {
		opt.Log.Warn("tceq nsr: malformed row", "line", warn.Line, "kind", string(warn.Kind),
			"fields", warn.Fields, "expected", warn.Expected, "sample", warn.Sample)
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("tceq: %s: close: %w", NSRDataset, err)
	}

	notes := fmt.Sprintf("nsr parse: %d rows, %d with an RN, %d malformed row(s)",
		w.Count(), withRN, rd.WarningCount())
	if rd.WarningCount() > 0 {
		notes += " — see log for detail"
	}
	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		Notes:       notes,
	}, nil
}

// checkNSRHeader verifies every expected column is present.
func checkNSRHeader(header []string) error {
	have := make(map[string]bool, len(header))
	for _, h := range header {
		have[field.Key(h)] = true
	}
	var missing []string
	for _, want := range NSRColumns {
		if !have[field.Key(want)] {
			missing = append(missing, want)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	want := make(map[string]bool, len(NSRColumns))
	for _, c := range NSRColumns {
		want[field.Key(c)] = true
	}
	var unexpected []string
	for _, h := range header {
		if !want[field.Key(h)] {
			unexpected = append(unexpected, h)
		}
	}
	return &SchemaDriftError{Dataset: NSRDataset, Missing: missing, Unexpected: unexpected}
}

// nsrRow converts one delimited record. It returns a populated application even
// when a date fails to convert, so that one bad cell costs one field rather
// than the whole row; the error is for the log.
func nsrRow(rec delimited.Record, unitID string) (NSRApplication, error) {
	get := func(col string) string { return field.Norm(rec.Get(col)) }

	app := NSRApplication{
		ProgramArea:     get(ColProgramArea),
		PermitNumber:    get(ColPermitNumber),
		PermitType:      get(ColPermitType),
		PermitStatus:    get(ColPermitStatus),
		ProjectNumber:   get(ColProjectNumber),
		CustomerName:    get(ColCustomerName),
		LegalName:       get(ColLegalName),
		CNNumber:        strings.ToUpper(get(ColCNNumber)),
		ProjectType:     get(ColProjectType),
		ProjectStatus:   get(ColProjectStatus),
		ProjectName:     get(ColProjectName),
		RegulatedEntity: get(ColRegulatedEnt),
		PhysicalLoc:     get(ColPhysicalLoc),
		RegionName:      get(ColRegionName),
		CountyName:      get(ColCountyName),
		NearCityName:    get(ColNearCityName),
		Rules:           get(ColRules),
		UnitID:          unitID,
		SourceLine:      rec.Line(),
	}
	app.RN = ExtractRN(rec.Map())

	var errs []error
	var err error
	// field.Date maps the "1-1-1900" sentinel (and its several other
	// spellings) to the zero time with a nil error, so a zero here means
	// "no date", never "1900".
	if app.ReceivedDate, err = rec.Date(ColReceivedDate); err != nil {
		errs = append(errs, err)
	}
	if app.CompleteDate, err = rec.Date(ColCompleteDate); err != nil {
		errs = append(errs, err)
	}
	if app.RenewalDate, err = rec.Date(ColRenewalDate); err != nil {
		errs = append(errs, err)
	}
	return app, errors.Join(errs...)
}
