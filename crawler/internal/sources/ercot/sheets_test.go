package ercot

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/parse/xlsx"
)

func openFixture(t *testing.T, name string) *xlsx.Workbook {
	t.Helper()
	wb, err := xlsx.OpenReader(bytes.NewReader(readFixture(t, name)))
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() { _ = wb.Close() })
	return wb
}

// TestOpenTable_FindsHeaderByMarkerNotByRowNumber is the anti-regression test
// for the single most brittle thing a parser of this report can do.
//
// The four sheets in one modern workbook have their headers on rows 31, 15, 8
// and 8, and the pre-2019 workbook puts the same table on row 22. Every one of
// those is discovered by scanning for the literal "INR" marker. No row number
// appears anywhere in the implementation.
func TestOpenTable_FindsHeaderByMarkerNotByRowNumber(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		fixture       string
		aliases       []string
		wantSheet     string
		wantHeaderRow int
		wantDataRow   int
	}{
		{"large_gen_header_is_on_row_31", fixtureJul2026, largeGenSheets, "Project Details - Large Gen", 31, 36},
		{"small_gen_header_is_on_row_15", fixtureJul2026, smallGenSheets, "Project Details - Small Gen", 15, 18},
		{"inactive_header_is_on_row_8", fixtureJul2026, inactiveSheets, "Inactive Projects", 8, 9},
		{"cancellation_header_is_on_row_8", fixtureJul2026, cancellationSheets, "Cancellation Update", 8, 9},
		{"commissioning_header_is_on_row_8", fixtureJul2026, commissioningSheet, "Commissioning Update", 8, 9},
		{"legacy_project_details_header_is_on_row_22", fixtureLegacy, largeGenSheets, "Project Details", 22, 26},
		{"legacy_cancellation_sheet_is_renamed", fixtureLegacy, cancellationSheets, "Project Cancellation Update", 8, 9},
		{"legacy_commissioning_sheet_is_renamed", fixtureLegacy, commissioningSheet, "Project Commissioning Update", 8, 9},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wb := openFixture(t, tc.fixture)
			got, err := openTable(wb, tc.aliases)
			if err != nil {
				t.Fatalf("openTable: %v", err)
			}
			if got.Sheet != tc.wantSheet {
				t.Errorf("Sheet = %q, want %q", got.Sheet, tc.wantSheet)
			}
			if got.HeaderRow != tc.wantHeaderRow {
				t.Errorf("HeaderRow = %d, want %d", got.HeaderRow, tc.wantHeaderRow)
			}
			if got.DataRow != tc.wantDataRow {
				t.Errorf("DataRow = %d, want %d", got.DataRow, tc.wantDataRow)
			}
		})
	}
}

// TestOpenTable_ComposesTheStackedHeader is the finding that docs/SOURCES.md's
// verbatim column list depends on.
//
// The Large Gen header is stacked across rows 31-35. Six of the thirty-one
// columns have NO text at all on row 31 — their names begin on row 32 and run
// down to row 34 or 35, with no merge joining them. Reading only the header row
// loses "Change indicators...", "Approval Date for Submission of Proof of Site
// Control", "Financial Security and Notice to Proceed Provided" and all three
// Planning Guide columns.
func TestOpenTable_ComposesTheStackedHeader(t *testing.T) {
	t.Parallel()
	wb := openFixture(t, fixtureJul2026)
	got, err := openTable(wb, largeGenSheets)
	if err != nil {
		t.Fatalf("openTable: %v", err)
	}

	// The verbatim column list from docs/SOURCES.md §1, in sheet order.
	want := []string{
		"INR",
		"Project Name",
		"GIM Study Phase",
		"Interconnecting Entity",
		"POI Location",
		"County",
		"CDR Reporting Zone",
		"Projected COD",
		"Fuel",
		"Technology",
		"Capacity (MW)",
		"Change indicators: Proj Name, MW Size, COD, SFS/NtP, FIS Request, Status Change INA-to-PLN",
		"Approval Date for Submission of Proof of Site Control",
		"Screening Study Started",
		"Screening Study Complete",
		"FIS Requested",
		"FIS Approved",
		"Economic Study Required",
		"IA Signed",
		"Financial Security and Notice to Proceed Provided",
		"Air Permit",
		"GHG Permit",
		"Water Availability",
		"Meets Planning Guide Section 6.9(1) Requirements for Inclusion in Planning Models",
		"Meets All Planning Guide Section 6.9 Requirements for Inclusion in Planning Models",
		"Meets Planning Guide QSA (Section 5.9) Prerequisites",
		"Construction Start",
		"Construction End",
		"Approved for Energization",
		"Approved for Synchronization",
		"Comment",
	}
	if !slices.Equal(got.Columns, want) {
		t.Errorf("composed header mismatch\n got: %#v\nwant: %#v", got.Columns, want)
	}
	// No placeholder may survive composition.
	for i, c := range got.Columns {
		if placeholderRE.MatchString(c) {
			t.Errorf("column %d is still a placeholder %q — the stacked header was not composed", i, c)
		}
		if strings.Contains(c, "(2)") {
			t.Errorf("column %d %q retains a de-duplication suffix", i, c)
		}
	}
}

// TestOpenTable_LegacyLayoutColumnsResolveThroughAliases asserts the pre-2019
// workbook's renamed columns are still found: "GINR Study Phase" and the
// Section 6.9 heading that lacks the word "All".
func TestOpenTable_LegacyLayoutColumnsResolveThroughAliases(t *testing.T) {
	t.Parallel()
	wb := openFixture(t, fixtureLegacy)
	got, err := openTable(wb, largeGenSheets)
	if err != nil {
		t.Fatalf("openTable: %v", err)
	}
	if i, ok := got.Col(colStudyPhase...); !ok {
		t.Error(`the alias "GIM Study Phase" did not resolve to the legacy "GINR Study Phase"`)
	} else if got.Columns[i] != "GINR Study Phase" {
		t.Errorf("resolved to %q, want the legacy spelling", got.Columns[i])
	}
	if _, ok := got.Col(colPG69All...); !ok {
		t.Error("the Section 6.9 column did not resolve under the legacy spelling")
	}
	// Columns the legacy layout genuinely lacks must report absent, not guess.
	if i, ok := got.Col(colEconStudy...); ok {
		t.Errorf("legacy layout should not have an Economic Study column, matched %q", got.Columns[i])
	}
}

// TestTable_MustColNamesWhatItFound asserts a schema drift produces a legible
// error rather than a silently empty column.
func TestTable_MustColNamesWhatItFound(t *testing.T) {
	t.Parallel()
	wb := openFixture(t, fixtureJul2026)
	tbl, err := openTable(wb, largeGenSheets)
	if err != nil {
		t.Fatalf("openTable: %v", err)
	}
	_, err = tbl.MustCol("A Column ERCOT Has Never Published")
	if err == nil {
		t.Fatal("MustCol should fail for an unknown column")
	}
	if !strings.Contains(err.Error(), "Project Details - Large Gen") ||
		!strings.Contains(err.Error(), "Capacity (MW)") {
		t.Errorf("error should name the sheet and the columns actually found, got: %v", err)
	}
}

// TestResolveSheet_MissingSheetIsTyped lets the parser treat an absent optional
// sheet (the 2018 layout has no small-gen sheet) as a skip rather than a fault.
func TestResolveSheet_MissingSheetIsTyped(t *testing.T) {
	t.Parallel()
	wb := openFixture(t, fixtureLegacy)
	_, err := resolveSheet(wb, smallGenSheets)
	if err == nil {
		t.Fatal("expected the legacy workbook to have no small-gen sheet")
	}
	if !errorsIs(err, ErrSheetMissing) {
		t.Errorf("error should wrap ErrSheetMissing, got %v", err)
	}
}

func errorsIs(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
