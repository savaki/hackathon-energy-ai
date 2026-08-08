package ercot

import (
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/xlsx"
)

// projectSheet is a resolved project-details sheet: the table plus the column
// positions of every field, looked up once rather than per row.
//
// It exists so that the record writer and the diff engine read a row through
// exactly the same code. If they diverged, the diff engine could report a
// change in a value the records never carried, which is the kind of bug that is
// only discovered by a customer.
type projectSheet struct {
	t    table
	cols projectCols
}

// projectCols holds the zero-based position of each field, or -1 when the
// layout does not have that column.
type projectCols struct {
	inr, name, phase, entity, poi, county, zone   int
	cod, fuel, tech, capacity, changeInd          int
	siteControl, screenStart, screenDone          int
	fisReq, fisApp, econ, iaSigned, finSec        int
	air, ghg, water                               int
	pg691, pg69All, pgQSA                         int
	constStart, constEnd, energize, sync, comment int
	modelReady                                    int
}

// openProjectSheet resolves a project-details sheet and its columns.
func openProjectSheet(wb *xlsx.Workbook, aliases []string) (*projectSheet, error) {
	t, err := openTable(wb, aliases)
	if err != nil {
		return nil, err
	}
	inr, err := t.MustCol(colINR...)
	if err != nil {
		return nil, err
	}
	idx := func(a ...string) int {
		i, _ := t.Col(a...)
		return i
	}
	return &projectSheet{
		t: t,
		cols: projectCols{
			inr:         inr,
			name:        idx(colProjectName...),
			phase:       idx(colStudyPhase...),
			entity:      idx(colEntity...),
			poi:         idx(colPOI...),
			county:      idx(colCounty...),
			zone:        idx(colZone...),
			cod:         idx(colCOD...),
			fuel:        idx(colFuel...),
			tech:        idx(colTechnology...),
			capacity:    idx(colCapacity...),
			changeInd:   idx(colChangeInd...),
			siteControl: idx(colSiteControl...),
			screenStart: idx(colScreenStart...),
			screenDone:  idx(colScreenComplete...),
			fisReq:      idx(colFISRequested...),
			fisApp:      idx(colFISApproved...),
			econ:        idx(colEconStudy...),
			iaSigned:    idx(colIASigned...),
			finSec:      idx(colFinSecurity...),
			air:         idx(colAirPermit...),
			ghg:         idx(colGHGPermit...),
			water:       idx(colWater...),
			pg691:       idx(colPG691...),
			pg69All:     idx(colPG69All...),
			pgQSA:       idx(colPGQSA...),
			constStart:  idx(colConstStart...),
			constEnd:    idx(colConstEnd...),
			energize:    idx(colEnergization...),
			sync:        idx(colSync...),
			comment:     idx(colComment...),
			modelReady:  idx(colModelReady...),
		},
	}, nil
}

// each calls fn for every valid project row.
//
// Rows whose INR column does not hold a well-formed INR are skipped and
// counted: ERCOT prints footnote paragraphs directly beneath these tables, in
// the INR column.
func (ps *projectSheet) each(wb *xlsx.Workbook, info EditionInfo, fn func(ProjectRecord) error) (parsed, skipped int, err error) {
	info.Sheet = ps.t.Sheet
	it, err := ps.t.rows(wb)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = it.Close() }()

	c := ps.cols
	for it.Next() {
		row := it.Row()
		id, ok := NormalizeINR(row.At(c.inr))
		if !ok {
			skipped++
			continue
		}
		info.RowNumber = it.RowNumber()

		capacity, capStated := parseCapacity(row.At(c.capacity))
		rec := ProjectRecord{
			INR:                   id,
			BaseINR:               baseINR(id),
			SplitSuffix:           splitSuffix(id),
			ProjectName:           at(row, c.name),
			InterconnectingEntity: at(row, c.entity),
			County:                at(row, c.county),
			CDRReportingZone:      at(row, c.zone),
			StudyPhase:            at(row, c.phase),
			ProjectedCOD:          dateAt(row, c.cod),
			Fuel:                  at(row, c.fuel),
			Technology:            at(row, c.tech),
			CapacityMW:            capacity,
			CapacityStated:        capStated,
			POI:                   ParsePOI(rawAt(row, c.poi)),
			Milestones: Milestones{
				SiteControlProofApproved: dateAt(row, c.siteControl),
				ScreeningStudyStarted:    dateAt(row, c.screenStart),
				ScreeningStudyComplete:   dateAt(row, c.screenDone),
				FISRequested:             dateAt(row, c.fisReq),
				FISApproved:              dateAt(row, c.fisApp),
				IASigned:                 dateAt(row, c.iaSigned),
				ConstructionStart:        dateAt(row, c.constStart),
				ConstructionEnd:          dateAt(row, c.constEnd),
				ApprovedForEnergization:  dateAt(row, c.energize),
				ApprovedForSync:          dateAt(row, c.sync),
				ModelReadyDate:           dateAt(row, c.modelReady),
			},
			PlanningGuide: PlanningGuide{
				Section69Part1: dateAt(row, c.pg691),
				Section69All:   dateAt(row, c.pg69All),
				QSASection59:   dateAt(row, c.pgQSA),
			},
			Permits: Permits{
				Air:   ParsePermit(at(row, c.air), c.air >= 0),
				GHG:   ParsePermit(at(row, c.ghg), c.ghg >= 0),
				Water: ParsePermit(at(row, c.water), c.water >= 0),
			},
			EconomicStudyRequired:   at(row, c.econ),
			FinancialSecurityAndNTP: at(row, c.finSec),
			ChangeIndicators:        at(row, c.changeInd),
			Comment:                 at(row, c.comment),
			Edition:                 info,
		}
		rec.Class = Classify(rec.Fuel, rec.Technology)

		if err := fn(rec); err != nil {
			return parsed, skipped, err
		}
		parsed++
	}
	if err := it.Err(); err != nil {
		return parsed, skipped, err
	}
	return parsed, skipped, nil
}

// at reads a normalised cell by position, tolerating an absent column (-1).
func at(row xlsx.Row, i int) string {
	if i < 0 {
		return ""
	}
	return row.At(i)
}

// rawAt reads a cell by position preserving embedded newlines, which POI
// Location needs: [xlsx.Row.At] normalises whitespace, and 102 of the 1,797
// live POI cells contain newlines that separate a location from a note.
func rawAt(row xlsx.Row, i int) string {
	cols := row.Columns()
	if i < 0 || i >= len(cols) {
		return at(row, i)
	}
	if v := row.Raw(cols[i]); v != "" {
		return v
	}
	return at(row, i)
}

// dateAt reads a date cell by position.
//
// field.Date collapses ERCOT's 1-1-1900 legacy sentinel — and its other
// spellings, including Excel serial 1 — to the zero time with a nil error, so
// the caller never sees a year-1900 date. An unparseable value also yields the
// zero time: a malformed cell must not cost the row.
func dateAt(row xlsx.Row, i int) time.Time {
	if i < 0 {
		return time.Time{}
	}
	t, err := field.Date(row.At(i))
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// parseCapacity reads a megawatt cell.
//
// Zero and negative are valid, never errors: ERCOT reports repowering projects
// as a net change against the original capacity, and for projects with
// self-serve load the figure is the maximum net MW available to the grid. The
// second return distinguishes a genuine 0 from a blank cell.
func parseCapacity(s string) (float64, bool) {
	if field.Empty(s) {
		return 0, false
	}
	v, err := field.Float(s)
	if err != nil {
		return 0, false
	}
	return v, true
}
