package eia

import (
	"fmt"
	"strconv"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/xlsx"
)

// SchemaVersion is the version of the [Generator] payload shape. Bump it when a
// field changes meaning, never when one is added.
const SchemaVersion = 1

// MinimumSurveyCapacityMW is the capacity floor of the EIA-860M survey.
// Generators below it are excluded from the file entirely, so their absence
// carries no information.
const MinimumSurveyCapacityMW = 1.0

// Coverage records what the source regime does and does not see. It is embedded
// in every emitted payload rather than left to documentation, because a
// consumer joining EIA-860M against an interconnection queue has to know that
// "not in EIA" means "not reported" and not "does not exist".
type Coverage struct {
	// Regime names the reporting programme these records came from.
	Regime string `json:"regime"`
	// Sheet is the workbook sheet within the release.
	Sheet string `json:"sheet"`
	// ReportMonth is the month the release describes, as EIA labels it.
	ReportMonth string `json:"report_month"` // "2026-06"
	// MinimumCapacityMW is the survey's capacity floor.
	MinimumCapacityMW float64 `json:"minimum_capacity_mw"`
	// Snapshot is true because EIA-860M is a monthly state snapshot, not an
	// event log: a status that changed twice between releases shows only its
	// final value, so month-over-month diffing understates churn.
	Snapshot bool `json:"snapshot"`
	// Limits are the human-readable coverage caveats, carried so a consumer
	// that never reads this package's documentation still sees them.
	Limits []string `json:"limits"`
}

// coverageFor builds the coverage note for one release and sheet.
func coverageFor(sheet string, r Release) Coverage {
	return Coverage{
		Regime:            "EIA-860M",
		Sheet:             sheet,
		ReportMonth:       r.ReportMonth(),
		MinimumCapacityMW: MinimumSurveyCapacityMW,
		Snapshot:          true,
		Limits: []string{
			"Generators under 1 MW are excluded from the EIA-860M survey; absence is not evidence of non-existence.",
			"Monthly snapshot, not an event log: intra-month status changes are not visible.",
			"Only the most recent release is retrievable from the canonical URL; earlier months redirect to an HTML index.",
			"Status reflects what the respondent reported as of EIA's data cut, which precedes publication.",
		},
	}
}

// Generator is one row of an EIA-860M inventory sheet.
//
// Capacity fields are float64 because EIA publishes tenths of a megawatt.
// Latitude and Longitude are pointers because absent coordinates are the whole
// reason a consumer would reach for this source, so "0,0" must never be
// confused with "not reported" — that point is in the Gulf of Guinea.
type Generator struct {
	EntityID   int64  `json:"entity_id,omitempty"`
	EntityName string `json:"entity_name"`
	PlantID    int64  `json:"plant_id"`
	PlantName  string `json:"plant_name"`

	PlantState string `json:"plant_state"`
	County     string `json:"county,omitempty"`
	// BalancingAuthorityCode is "ERCO" for the ERCOT interconnection. It is
	// blank for generators that are not in a balancing authority's footprint.
	BalancingAuthorityCode string `json:"balancing_authority_code,omitempty"`
	Sector                 string `json:"sector,omitempty"`

	GeneratorID string `json:"generator_id"`
	UnitCode    string `json:"unit_code,omitempty"`

	NameplateCapacityMW  float64 `json:"nameplate_capacity_mw"`
	NetSummerCapacityMW  float64 `json:"net_summer_capacity_mw"`
	NetWinterCapacityMW  float64 `json:"net_winter_capacity_mw"`
	Technology           string  `json:"technology,omitempty"`
	EnergySourceCode     string  `json:"energy_source_code,omitempty"`
	PrimeMoverCode       string  `json:"prime_mover_code,omitempty"`
	PlannedOperationDate string  `json:"planned_operation_date,omitempty"` // "2026-06", month precision

	// StatusCode is the code parsed out of the cell's parenthesised prefix.
	StatusCode StatusCode `json:"status_code,omitempty"`
	// StatusRank is StatusCode.Rank: 1..7 on the construction ladder, 0 off it.
	// Compare this, not the code.
	StatusRank int `json:"status_rank"`
	// StatusOnLadder distinguishes "rank 0 because off-ladder" from "rank 0
	// because unknown", which the rank alone cannot express.
	StatusOnLadder bool `json:"status_on_ladder"`
	// StatusText is the description exactly as EIA published it.
	StatusText string `json:"status_text,omitempty"`

	Latitude  *float64 `json:"latitude,omitempty"`
	Longitude *float64 `json:"longitude,omitempty"`

	// ReportMonth is the release this row was published in, "YYYY-MM".
	ReportMonth string `json:"report_month"`
	// SheetName is the inventory sheet the row came from.
	SheetName string `json:"sheet_name"`
	// SourceRow is the 1-based worksheet row, so a human can open the file.
	SourceRow int `json:"source_row"`

	Coverage Coverage `json:"coverage"`
}

// NaturalKey returns the parts that identify this generator across releases.
// Plant ID is EIA's stable plant identifier and Generator ID is unique within
// a plant, so the pair survives a plant being renamed or resold.
func (g Generator) NaturalKey() []string {
	return []string{strconv.FormatInt(g.PlantID, 10), g.GeneratorID}
}

// column names on the inventory sheets, verified against the June 2026 release.
const (
	colEntityID      = "Entity ID"
	colEntityName    = "Entity Name"
	colPlantID       = "Plant ID"
	colPlantName     = "Plant Name"
	colPlantState    = "Plant State"
	colCounty        = "County"
	colBACode        = "Balancing Authority Code"
	colSector        = "Sector"
	colGeneratorID   = "Generator ID"
	colUnitCode      = "Unit Code"
	colNameplateMW   = "Nameplate Capacity (MW)"
	colNetSummerMW   = "Net Summer Capacity (MW)"
	colNetWinterMW   = "Net Winter Capacity (MW)"
	colTechnology    = "Technology"
	colEnergySource  = "Energy Source Code"
	colPrimeMover    = "Prime Mover Code"
	colPlannedOpMon  = "Planned Operation Month"
	colPlannedOpYear = "Planned Operation Year"
	colStatus        = "Status"
	colLatitude      = "Latitude"
	colLongitude     = "Longitude"
)

// RowWarning reports a cell that could not be converted. Parsing continues:
// one unparseable coordinate must not discard the project it belongs to.
type RowWarning struct {
	Row    int    `json:"row"`
	Column string `json:"column"`
	Value  string `json:"value"`
	Err    error  `json:"-"`
}

func (w RowWarning) Error() string {
	return fmt.Sprintf("row %d, column %q: %v", w.Row, w.Column, w.Err)
}

// generatorFrom converts one sheet row into a payload, collecting per-cell
// conversion failures as warnings rather than failing the row.
func generatorFrom(row xlsx.Row, rel Release, sheet string) (Generator, []RowWarning) {
	var warns []RowWarning
	warn := func(col string, err error) {
		if err != nil {
			warns = append(warns, RowWarning{Row: row.Number(), Column: col, Value: row.Get(col), Err: err})
		}
	}

	entityID, err := row.Int(colEntityID)
	warn(colEntityID, err)
	plantID, err := row.Int(colPlantID)
	warn(colPlantID, err)
	nameplate, err := row.Float(colNameplateMW)
	warn(colNameplateMW, err)
	summer, err := row.Float(colNetSummerMW)
	warn(colNetSummerMW, err)
	winter, err := row.Float(colNetWinterMW)
	warn(colNetWinterMW, err)

	code, text, err := ParseStatus(row.Get(colStatus))
	warn(colStatus, err)

	g := Generator{
		EntityID:               entityID,
		EntityName:             row.Get(colEntityName),
		PlantID:                plantID,
		PlantName:              row.Get(colPlantName),
		PlantState:             row.Get(colPlantState),
		County:                 row.Get(colCounty),
		BalancingAuthorityCode: row.Get(colBACode),
		Sector:                 row.Get(colSector),
		GeneratorID:            row.Get(colGeneratorID),
		UnitCode:               row.Get(colUnitCode),
		NameplateCapacityMW:    nameplate,
		NetSummerCapacityMW:    summer,
		NetWinterCapacityMW:    winter,
		Technology:             row.Get(colTechnology),
		EnergySourceCode:       row.Get(colEnergySource),
		PrimeMoverCode:         row.Get(colPrimeMover),
		PlannedOperationDate:   plannedOperation(row),
		StatusCode:             code,
		StatusRank:             code.Rank(),
		StatusOnLadder:         code.OnLadder(),
		StatusText:             text,
		ReportMonth:            rel.ReportMonth(),
		SheetName:              sheet,
		SourceRow:              row.Number(),
		Coverage:               coverageFor(sheet, rel),
	}
	g.Latitude, err = coordinate(row, colLatitude, 90)
	warn(colLatitude, err)
	g.Longitude, err = coordinate(row, colLongitude, 180)
	warn(colLongitude, err)
	return g, warns
}

// plannedOperation renders the planned-operation month and year as "YYYY-MM".
// EIA writes a single space in both cells when there is no planned date, and
// publishes month and year in separate columns, so joining them here keeps
// every consumer from re-deriving the same string.
func plannedOperation(row xlsx.Row) string {
	if !row.Has(colPlannedOpYear) {
		return ""
	}
	year, err := row.Int(colPlannedOpYear)
	if err != nil || year <= 0 {
		return ""
	}
	month, err := row.Int(colPlannedOpMon)
	if err != nil || month < 1 || month > 12 {
		// A year with no usable month is still worth keeping.
		return fmt.Sprintf("%04d", year)
	}
	return fmt.Sprintf("%04d-%02d", year, month)
}

// coordinate reads a latitude or longitude, returning nil for a blank cell so
// that "not reported" is distinguishable from the valid coordinate 0. A value
// outside the valid range is rejected with an error and treated as absent.
func coordinate(row xlsx.Row, col string, limit float64) (*float64, error) {
	if !row.Has(col) || field.Empty(row.Get(col)) {
		return nil, nil
	}
	v, err := row.Float(col)
	if err != nil {
		return nil, err
	}
	if v < -limit || v > limit {
		return nil, fmt.Errorf("%s %g out of range [-%g,%g]", col, v, limit, limit)
	}
	return &v, nil
}

// Release identifies one monthly EIA-860M publication.
type Release struct {
	Year  int
	Month time.Month
}

// ReportMonth renders the release as "YYYY-MM".
func (r Release) ReportMonth() string { return fmt.Sprintf("%04d-%02d", r.Year, int(r.Month)) }

// FileName returns the workbook file name EIA publishes for this release,
// for example "june_generator2026.xlsx". The month is the full English name in
// lower case; this is EIA's convention, not a guess.
func (r Release) FileName() string {
	return fmt.Sprintf("%s_generator%04d.xlsx", lowerMonth(r.Month), r.Year)
}

// String renders the release as "YYYY-MM".
func (r Release) String() string { return r.ReportMonth() }

// Valid reports whether the release is a plausible EIA-860M release rather than
// a zero value or a typo.
func (r Release) Valid() bool {
	return r.Year >= 2015 && r.Year <= 2100 && r.Month >= time.January && r.Month <= time.December
}

// AddMonths returns the release n months later, or earlier when n is negative.
func (r Release) AddMonths(n int) Release {
	t := time.Date(r.Year, r.Month, 1, 0, 0, 0, 0, time.UTC).AddDate(0, n, 0)
	return Release{Year: t.Year(), Month: t.Month()}
}

// ReleaseFromTime returns the release covering t.
func ReleaseFromTime(t time.Time) Release {
	u := t.UTC()
	return Release{Year: u.Year(), Month: u.Month()}
}

// ParseRelease reads a "YYYY-MM" release identifier.
func ParseRelease(s string) (Release, error) {
	t, err := time.Parse("2006-01", field.Norm(s))
	if err != nil {
		return Release{}, fmt.Errorf("eia: invalid release %q, want YYYY-MM: %w", s, err)
	}
	return Release{Year: t.Year(), Month: t.Month()}, nil
}

var monthNames = [...]string{
	"january", "february", "march", "april", "may", "june",
	"july", "august", "september", "october", "november", "december",
}

func lowerMonth(m time.Month) string {
	if m < time.January || m > time.December {
		return ""
	}
	return monthNames[m-1]
}
