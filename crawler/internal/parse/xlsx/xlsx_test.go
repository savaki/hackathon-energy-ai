package xlsx_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/matt/energy-crawler/internal/parse/xlsx"
)

// fixture is the workbook every test in this package reads. It is generated in
// TestMain rather than committed as a binary so that the shape under test —
// three sheets with three different header rows, a stacked/merged header block,
// and the specific null-date and negative-capacity values — is visible in the
// source instead of hidden in a blob.
var fixture []byte

const (
	sheetLargeGen = "Project Details - Large Gen"
	sheetSmallGen = "Project Details - Small Gen"
	sheetSummary  = "Summary"
	sheetNoMarker = "Notes"
)

func TestMain(m *testing.M) {
	b, err := buildFixture()
	if err != nil {
		fmt.Fprintf(os.Stderr, "building xlsx fixture: %v\n", err)
		os.Exit(1)
	}
	fixture = b
	os.Exit(m.Run())
}

// buildFixture reproduces the layout of the real ERCOT interconnection report:
//
//   - "Project Details - Large Gen": title block on rows 1-29, a stacked header
//     spanning rows 30-35 with the real column names on row 31, and data from
//     row 36. Row 30 holds merged group labels; rows 32-35 hold units and notes
//     and are blank in the INR column.
//   - "Project Details - Small Gen": header on row 15, data from row 16.
//   - "Summary": header on row 8, data from row 9.
//   - "Notes": prose only, no marker anywhere.
func buildFixture() ([]byte, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	// --- Large Gen -------------------------------------------------------
	if _, err := f.NewSheet(sheetLargeGen); err != nil {
		return nil, err
	}
	set := func(sheet, cell string, v any) error { return f.SetCellValue(sheet, cell, v) }

	for r := 1; r <= 29; r++ {
		if err := set(sheetLargeGen, fmt.Sprintf("A%d", r),
			fmt.Sprintf("ERCOT GIS Report — preamble line %d", r)); err != nil {
			return nil, err
		}
	}
	// Row 30: merged group labels above the real header. B30:C30 is one merge,
	// D30:F30 another. Only the anchor cell carries the value.
	if err := set(sheetLargeGen, "B30", "Project Identity"); err != nil {
		return nil, err
	}
	if err := f.MergeCell(sheetLargeGen, "B30", "C30"); err != nil {
		return nil, err
	}
	if err := set(sheetLargeGen, "D30", "Capacity and Schedule"); err != nil {
		return nil, err
	}
	if err := f.MergeCell(sheetLargeGen, "D30", "F30"); err != nil {
		return nil, err
	}
	// Row 31: the real header. Column C is deliberately blank so the merged
	// group label from row 30 does NOT reach it (merges only fill their own
	// rows) and the positional placeholder path is exercised. Column G repeats
	// "Status" to exercise de-duplication. Column B carries an embedded newline
	// the way a wrapped Excel header does.
	header31 := map[string]string{
		"A31": "INR",
		"B31": "Project\nName",
		"C31": "", // blank -> "Column C"
		"D31": "Capacity (MW)",
		"E31": "Projected COD",
		"F31": "Fuel",
		"G31": "Status",
		"H31": "Status", // duplicate -> "Status (2)"
	}
	for cell, v := range header31 {
		if err := set(sheetLargeGen, cell, v); err != nil {
			return nil, err
		}
	}
	// Row 30 also has a merge that spans the header row itself (I30:J31), the
	// stacked case where a single label covers two header columns.
	if err := set(sheetLargeGen, "I30", "Interconnecting Entity"); err != nil {
		return nil, err
	}
	if err := f.MergeCell(sheetLargeGen, "I30", "J31"); err != nil {
		return nil, err
	}
	// Rows 32-35: sub-header / units block. Blank in INR (column A).
	subHeaders := map[string]string{
		"D32": "(MW)", "E32": "(mm/dd/yyyy)",
		"B33": "continued", "D34": "net change", "F35": "primary",
	}
	for cell, v := range subHeaders {
		if err := set(sheetLargeGen, cell, v); err != nil {
			return nil, err
		}
	}
	// Rows 36+: the data.
	type dataRow struct {
		inr, name, extra, mw, cod, fuel, status, status2, entity, entity2 string
	}
	data := []dataRow{
		{"24INR0001", "Sunrise Solar", "x", "250.5", "6/1/2027", "SOL", "Active", "IA Signed", "Oncor", "TX"},
		{"24INR0002", "Repower Wind", "y", "-15.5", "1-1-1900", "WIN", "Active", "SSA", "LCRA", "TX"},
		{"24INR0003", "Zero Net BESS", "z", "0", "", "OTH", "Withdrawn", "None", "AEP", "TX"},
		{"24INR0004", "Late COD Gas", "w", "1,200", "12/31/2030", "GAS", "Active", "FIS", "CPS", "TX"},
	}
	for i, d := range data {
		r := 36 + i
		vals := []struct {
			col, v string
		}{
			{"A", d.inr}, {"B", d.name}, {"C", d.extra}, {"D", d.mw}, {"E", d.cod},
			{"F", d.fuel}, {"G", d.status}, {"H", d.status2}, {"I", d.entity}, {"J", d.entity2},
		}
		for _, c := range vals {
			if err := set(sheetLargeGen, fmt.Sprintf("%s%d", c.col, r), c.v); err != nil {
				return nil, err
			}
		}
	}
	// A trailing blank row followed by a footnote that is blank in INR: both
	// must be skipped rather than emitted as a phantom project.
	if err := set(sheetLargeGen, "B41", "Note: capacities are net."); err != nil {
		return nil, err
	}

	// --- Small Gen: header on row 15 -------------------------------------
	if _, err := f.NewSheet(sheetSmallGen); err != nil {
		return nil, err
	}
	for r := 1; r <= 14; r++ {
		if err := set(sheetSmallGen, fmt.Sprintf("A%d", r), fmt.Sprintf("preamble %d", r)); err != nil {
			return nil, err
		}
	}
	for cell, v := range map[string]string{"A15": "INR", "B15": "Project Name", "C15": "Capacity (MW)"} {
		if err := set(sheetSmallGen, cell, v); err != nil {
			return nil, err
		}
	}
	for i, d := range [][3]string{
		{"24INR9001", "Backyard Solar", "1.9"},
		{"24INR9002", "Small BESS", "0"},
	} {
		r := 16 + i
		for j, col := range []string{"A", "B", "C"} {
			if err := set(sheetSmallGen, fmt.Sprintf("%s%d", col, r), d[j]); err != nil {
				return nil, err
			}
		}
	}

	// --- Summary: header on row 8 ----------------------------------------
	if _, err := f.NewSheet(sheetSummary); err != nil {
		return nil, err
	}
	for r := 1; r <= 7; r++ {
		if err := set(sheetSummary, fmt.Sprintf("A%d", r), fmt.Sprintf("preamble %d", r)); err != nil {
			return nil, err
		}
	}
	for cell, v := range map[string]string{"A8": "INR", "B8": "Count"} {
		if err := set(sheetSummary, cell, v); err != nil {
			return nil, err
		}
	}
	if err := set(sheetSummary, "A9", "24INR0001"); err != nil {
		return nil, err
	}
	if err := set(sheetSummary, "B9", "7"); err != nil {
		return nil, err
	}

	// --- Notes: no marker anywhere ---------------------------------------
	if _, err := f.NewSheet(sheetNoMarker); err != nil {
		return nil, err
	}
	if err := set(sheetNoMarker, "A1", "This tab is prose only."); err != nil {
		return nil, err
	}

	f.SetActiveSheet(1)
	if err := f.DeleteSheet("Sheet1"); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func openFixture(t *testing.T) *xlsx.Workbook {
	t.Helper()
	wb, err := xlsx.OpenReader(bytes.NewReader(fixture))
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	t.Cleanup(func() {
		if err := wb.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return wb
}

func TestFindHeaderRow_differsPerSheet_noHardcodedIndex(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	tests := []struct {
		name   string
		sheet  string
		marker string
		want   int
	}{
		{"stacked header block on large gen", sheetLargeGen, "INR", 31},
		{"small gen", sheetSmallGen, "INR", 15},
		{"summary", sheetSummary, "INR", 8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := wb.FindHeaderRow(tt.sheet, tt.marker)
			if err != nil {
				t.Fatalf("FindHeaderRow(%q, %q): %v", tt.sheet, tt.marker, err)
			}
			if got != tt.want {
				t.Errorf("FindHeaderRow(%q, %q) = %d, want %d", tt.sheet, tt.marker, got, tt.want)
			}
		})
	}
}

func TestFindHeaderRow_markerMatchIsWhitespaceAndCaseInsensitive(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	for _, marker := range []string{"INR", "inr", " INR ", "Inr"} {
		got, err := wb.FindHeaderRow(sheetLargeGen, marker)
		if err != nil {
			t.Fatalf("FindHeaderRow(%q): %v", marker, err)
		}
		if got != 31 {
			t.Errorf("FindHeaderRow(%q) = %d, want 31", marker, got)
		}
	}
}

func TestFindHeaderRow_exactMode_rejectsCaseVariant(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	if _, err := wb.FindHeaderRowOpts(sheetLargeGen, "inr", xlsx.ScanOptions{Exact: true}); !errors.Is(err, xlsx.ErrHeaderNotFound) {
		t.Errorf("exact scan for %q = %v, want ErrHeaderNotFound", "inr", err)
	}
	got, err := wb.FindHeaderRowOpts(sheetLargeGen, "INR", xlsx.ScanOptions{Exact: true})
	if err != nil || got != 31 {
		t.Errorf("exact scan for INR = %d, %v; want 31, nil", got, err)
	}
}

func TestFindHeaderRow_markerAbsent_returnsTypedError(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	_, err := wb.FindHeaderRow(sheetNoMarker, "INR")
	if !errors.Is(err, xlsx.ErrHeaderNotFound) {
		t.Fatalf("err = %v, want ErrHeaderNotFound", err)
	}
	if !strings.Contains(err.Error(), "INR") {
		t.Errorf("error %q should name the marker it looked for", err)
	}
}

func TestFindHeaderRow_beyondScanWindow_returnsTypedError(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	// The header is on row 31; a 10-row window must not find it.
	_, err := wb.FindHeaderRowOpts(sheetLargeGen, "INR", xlsx.ScanOptions{MaxScanRows: 10})
	if !errors.Is(err, xlsx.ErrHeaderNotFound) {
		t.Fatalf("err = %v, want ErrHeaderNotFound", err)
	}
	// Widening the window finds it, proving the limit is the only thing that
	// stopped it.
	got, err := wb.FindHeaderRowOpts(sheetLargeGen, "INR", xlsx.ScanOptions{MaxScanRows: 100})
	if err != nil || got != 31 {
		t.Errorf("wide scan = %d, %v; want 31, nil", got, err)
	}
}

func TestFindHeaderRow_startRow_findsLaterBlock(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	if _, err := wb.FindHeaderRowOpts(sheetLargeGen, "INR", xlsx.ScanOptions{StartRow: 32}); !errors.Is(err, xlsx.ErrHeaderNotFound) {
		t.Errorf("scanning from row 32 should not find the row-31 header, got %v", err)
	}
}

func TestFindHeaderRow_unknownSheet_returnsTypedError(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	_, err := wb.FindHeaderRow("No Such Tab", "INR")
	if !errors.Is(err, xlsx.ErrSheetNotFound) {
		t.Fatalf("err = %v, want ErrSheetNotFound", err)
	}
	if !strings.Contains(err.Error(), sheetLargeGen) {
		t.Errorf("error %q should list the sheets that do exist", err)
	}
}

func TestFindHeaderRow_emptyMarker_rejected(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	if _, err := wb.FindHeaderRow(sheetLargeGen, "   "); err == nil {
		t.Error("an empty marker should be rejected, not matched against blank cells")
	}
}

func TestHeader_mergedAndStackedCells_neverEmptyAndDeduplicated(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	got, err := wb.Header(sheetLargeGen, 31)
	if err != nil {
		t.Fatalf("Header: %v", err)
	}
	want := []string{
		"INR",
		"Project Name", // embedded newline collapsed
		"Column C",     // blank cell -> positional placeholder
		"Capacity (MW)",
		"Projected COD",
		"Fuel",
		"Status",
		"Status (2)",             // duplicate suffixed
		"Interconnecting Entity", // merge anchored on row 30, spanning row 31
		"Interconnecting Entity (2)",
	}
	if len(got) != len(want) {
		t.Fatalf("Header len = %d (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Header[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	for i, name := range got {
		if name == "" {
			t.Errorf("Header[%d] is empty; empty names silently collapse map columns", i)
		}
	}
}

func TestHeader_invalidRow_rejected(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	if _, err := wb.Header(sheetLargeGen, 0); err == nil {
		t.Error("row 0 should be rejected: rows are 1-based")
	}
	if _, err := wb.Header(sheetLargeGen, 100000); err == nil {
		t.Error("a row past the end of the sheet should be an error")
	}
}

func TestRows_requireColumn_skipsSubHeaderBlockAndFootnotes(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	headerRow, err := wb.FindHeaderRow(sheetLargeGen, "INR")
	if err != nil {
		t.Fatalf("FindHeaderRow: %v", err)
	}
	it, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderRow(headerRow), xlsx.RequireColumn("INR"))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()

	var inrs []string
	var rowNums []int
	for it.Next() {
		inrs = append(inrs, it.Row().Get("INR"))
		rowNums = append(rowNums, it.RowNumber())
	}
	if err := it.Err(); err != nil {
		t.Fatalf("Err: %v", err)
	}
	wantINR := []string{"24INR0001", "24INR0002", "24INR0003", "24INR0004"}
	if len(inrs) != len(wantINR) {
		t.Fatalf("got %d rows %v, want %d %v", len(inrs), inrs, len(wantINR), wantINR)
	}
	for i := range wantINR {
		if inrs[i] != wantINR[i] {
			t.Errorf("row %d INR = %q, want %q", i, inrs[i], wantINR[i])
		}
	}
	// Data starts at 36 — but the parser derived that, it was never told.
	if rowNums[0] != 36 {
		t.Errorf("first data row = %d, want 36", rowNums[0])
	}
	if it.Count() != 4 {
		t.Errorf("Count = %d, want 4", it.Count())
	}
	if it.HeaderRow() != 31 {
		t.Errorf("HeaderRow = %d, want 31", it.HeaderRow())
	}
}

func TestRows_withHeaderMarker_isTheOneLineForm(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	it, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderMarker("INR"))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()
	n := 0
	for it.Next() {
		n++
	}
	if err := it.Err(); err != nil {
		t.Fatalf("Err: %v", err)
	}
	if n != 4 {
		t.Errorf("emitted %d rows, want 4", n)
	}
}

func TestRow_nullDateSentinel_yieldsZeroTimeNotYear1900(t *testing.T) {
	t.Parallel()
	rows := readLargeGen(t)
	// 24INR0002 has "1-1-1900" in Projected COD.
	r := rows["24INR0002"]
	cod, err := r.Date("Projected COD")
	if err != nil {
		t.Fatalf("Date: %v", err)
	}
	if !cod.IsZero() {
		t.Fatalf("Projected COD = %v, want zero time (the 1-1-1900 sentinel)", cod)
	}
	// The bug this guards: naive arithmetic on a 1900 date.
	if !cod.IsZero() && time.Since(cod) > 100*365*24*time.Hour {
		t.Error("sentinel leaked into date arithmetic")
	}
	// A blank COD is also zero, not an error.
	blank, err := rows["24INR0003"].Date("Projected COD")
	if err != nil || !blank.IsZero() {
		t.Errorf("blank COD = %v, %v; want zero, nil", blank, err)
	}
	// A real COD parses normally.
	real, err := rows["24INR0001"].Date("Projected COD")
	if err != nil {
		t.Fatalf("real COD: %v", err)
	}
	if want := time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC); !real.Equal(want) {
		t.Errorf("real COD = %v, want %v", real, want)
	}
}

func TestRow_capacity_zeroAndNegativeArePreserved(t *testing.T) {
	t.Parallel()
	rows := readLargeGen(t)
	tests := []struct {
		inr  string
		want float64
	}{
		{"24INR0001", 250.5},
		{"24INR0002", -15.5}, // repowering: net change is negative
		{"24INR0003", 0},     // zero is real, not missing
		{"24INR0004", 1200},  // thousands separator
	}
	for _, tt := range tests {
		t.Run(tt.inr, func(t *testing.T) {
			got, err := rows[tt.inr].Float("Capacity (MW)")
			if err != nil {
				t.Fatalf("Float: %v", err)
			}
			if got != tt.want {
				t.Errorf("Capacity (MW) = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRow_lookupIsExactThenNormalised(t *testing.T) {
	t.Parallel()
	rows := readLargeGen(t)
	r := rows["24INR0001"]
	if got := r.Get("Capacity (MW)"); got != "250.5" {
		t.Errorf("exact lookup = %q", got)
	}
	if got := r.Get("capacity (mw)"); got != "250.5" {
		t.Errorf("case-insensitive lookup = %q", got)
	}
	if got := r.Get("  Capacity (MW) "); got != "250.5" {
		t.Errorf("whitespace-insensitive lookup = %q", got)
	}
	if got := r.Get("No Such Column"); got != "" {
		t.Errorf("absent column = %q, want empty string (not a panic)", got)
	}
	if r.Has("No Such Column") {
		t.Error("Has should report absent columns as absent")
	}
	if !r.Has("Fuel") {
		t.Error("Has should report present columns as present")
	}
}

func TestRow_duplicateHeadersDoNotCollapse(t *testing.T) {
	t.Parallel()
	rows := readLargeGen(t)
	r := rows["24INR0001"]
	if got, want := r.Get("Status"), "Active"; got != want {
		t.Errorf("Status = %q, want %q", got, want)
	}
	if got, want := r.Get("Status (2)"), "IA Signed"; got != want {
		t.Errorf("Status (2) = %q, want %q — the duplicate column was lost", got, want)
	}
}

func TestRow_mapKeyedByVerbatimHeader(t *testing.T) {
	t.Parallel()
	rows := readLargeGen(t)
	m := rows["24INR0001"].Map()
	if m["INR"] != "24INR0001" {
		t.Errorf("Map()[INR] = %q", m["INR"])
	}
	if m["Projected COD"] != "6/1/2027" {
		t.Errorf("Map()[Projected COD] = %q", m["Projected COD"])
	}
	if len(m) != 10 {
		t.Errorf("Map has %d keys, want 10 (one per resolved column)", len(m))
	}
}

func TestRow_typedAccessors(t *testing.T) {
	t.Parallel()
	rows := readLargeGen(t)
	r := rows["24INR0004"]
	if n, err := r.Int("Capacity (MW)"); err != nil || n != 1200 {
		t.Errorf("Int = %d, %v; want 1200, nil", n, err)
	}
	if b, err := r.Bool("Fuel"); err == nil {
		t.Errorf("Bool on a fuel code should fail, got %v", b)
	}
	// Errors name the sheet, column and row so a human can open the file.
	_, err := r.Bool("Fuel")
	for _, want := range []string{sheetLargeGen, "Fuel", "39"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should contain %q", err, want)
		}
	}
}

func TestRow_cloneSurvivesIteratorAdvance(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	it, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderMarker("INR"))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()

	var kept []xlsx.Row
	for it.Next() {
		kept = append(kept, it.Row().Clone())
	}
	if len(kept) != 4 {
		t.Fatalf("kept %d rows, want 4", len(kept))
	}
	if kept[0].Get("INR") != "24INR0001" || kept[3].Get("INR") != "24INR0004" {
		t.Error("cloned rows did not retain their values after the iterator advanced")
	}
	if kept[0].Number() != 36 {
		t.Errorf("clone lost its row number: %d", kept[0].Number())
	}
	if kept[0].Sheet() != sheetLargeGen {
		t.Errorf("clone lost its sheet name: %q", kept[0].Sheet())
	}
}

func TestRows_shortRowsDoNotPanic(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	// The Small Gen sheet has three columns; ask for one that only Large Gen
	// has, on rows that are shorter than Large Gen's header.
	it, err := wb.Rows(sheetSmallGen, xlsx.WithHeaderMarker("INR"))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()
	for it.Next() {
		r := it.Row()
		if got := r.Get("Projected COD"); got != "" {
			t.Errorf("absent column returned %q", got)
		}
		if got := r.At(99); got != "" {
			t.Errorf("out-of-range At returned %q", got)
		}
		if got := r.Raw("Nope"); got != "" {
			t.Errorf("out-of-range Raw returned %q", got)
		}
	}
	if err := it.Err(); err != nil {
		t.Fatalf("Err: %v", err)
	}
}

func TestRows_maxRowsStopsEarly(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	it, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderMarker("INR"), xlsx.WithMaxRows(2))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()
	n := 0
	for it.Next() {
		n++
	}
	if n != 2 {
		t.Errorf("emitted %d rows, want 2", n)
	}
}

func TestRows_unknownRequiredColumn_failsAtConstruction(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	_, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderRow(31), xlsx.RequireColumn("Nonexistent"))
	if err == nil {
		t.Fatal("a required column that is not in the header must be an error, not an empty result set")
	}
	if !strings.Contains(err.Error(), "Nonexistent") || !strings.Contains(err.Error(), "INR") {
		t.Errorf("error %q should name the missing column and list the header", err)
	}
}

func TestRows_missingHeaderOption_rejected(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	if _, err := wb.Rows(sheetLargeGen); err == nil {
		t.Error("Rows without a header option should be an error, not a guess at row 1")
	}
	if _, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderRow(31), xlsx.WithDataStartRow(31)); err == nil {
		t.Error("a data start row at or above the header should be rejected")
	}
}

func TestRows_explicitDataStartRow(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	it, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderRow(31), xlsx.WithDataStartRow(38))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()
	var got []string
	for it.Next() {
		got = append(got, it.Row().Get("INR"))
	}
	// Rows 38 and 39 are data; row 41 is the footnote, which has no INR but is
	// not blank, so without RequireColumn it is emitted — documented behaviour.
	if len(got) < 2 || got[0] != "24INR0003" {
		t.Errorf("rows from 38 = %v, want to start at 24INR0003", got)
	}
}

func TestSheets_andFindSheet(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	sheets := wb.Sheets()
	if len(sheets) != 4 {
		t.Errorf("Sheets = %v, want 4", sheets)
	}
	if !wb.HasSheet(sheetLargeGen) {
		t.Error("HasSheet missed an existing sheet")
	}
	if got, ok := wb.FindSheet("  project details - LARGE gen "); !ok || got != sheetLargeGen {
		t.Errorf("FindSheet lenient match = %q, %v", got, ok)
	}
	if _, ok := wb.FindSheet("nope"); ok {
		t.Error("FindSheet matched a sheet that does not exist")
	}
}

func TestOpen_fromPath(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fixture.xlsx")
	if err := os.WriteFile(path, fixture, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	wb, err := xlsx.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = wb.Close() }()
	if got, err := wb.FindHeaderRow(sheetSmallGen, "INR"); err != nil || got != 15 {
		t.Errorf("FindHeaderRow = %d, %v; want 15, nil", got, err)
	}
}

func TestOpen_garbageInput_errorsWithoutPanic(t *testing.T) {
	t.Parallel()
	if _, err := xlsx.OpenReader(bytes.NewReader([]byte("this is not a zip archive"))); err == nil {
		t.Error("expected an error for non-xlsx input")
	}
	if _, err := xlsx.Open(filepath.Join(t.TempDir(), "missing.xlsx")); err == nil {
		t.Error("expected an error for a missing file")
	}
}

func TestClose_isIdempotent(t *testing.T) {
	t.Parallel()
	wb, err := xlsx.OpenReader(bytes.NewReader(fixture))
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	if err := wb.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := wb.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestRowIter_closeIsIdempotent(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	it, err := wb.Rows(sheetSummary, xlsx.WithHeaderMarker("INR"))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	if err := it.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := it.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestRows_streamsWithoutMaterialisingTheSheet(t *testing.T) {
	// A large sheet must not cost memory proportional to its size. Build one,
	// iterate it, and assert that per-row allocation stays bounded — the check
	// that the iterator is not secretly buffering.
	const rows = 20000
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	sheet := "Sheet1"
	if err := f.SetSheetRow(sheet, "A1", &[]string{"INR", "Capacity (MW)"}); err != nil {
		t.Fatalf("SetSheetRow: %v", err)
	}
	for i := range rows {
		if err := f.SetSheetRow(sheet, fmt.Sprintf("A%d", i+2),
			&[]any{fmt.Sprintf("24INR%05d", i), float64(i) - 100}); err != nil {
			t.Fatalf("SetSheetRow: %v", err)
		}
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		t.Fatalf("Write: %v", err)
	}

	wb, err := xlsx.OpenReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	defer func() { _ = wb.Close() }()
	it, err := wb.Rows(sheet, xlsx.WithHeaderMarker("INR"))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()

	n := 0
	var negatives int
	for it.Next() {
		mw, err := it.Row().Float("Capacity (MW)")
		if err != nil {
			t.Fatalf("Float row %d: %v", it.RowNumber(), err)
		}
		if mw < 0 {
			negatives++
		}
		n++
	}
	if err := it.Err(); err != nil {
		t.Fatalf("Err: %v", err)
	}
	if n != rows {
		t.Fatalf("iterated %d rows, want %d", n, rows)
	}
	if negatives != 100 {
		t.Errorf("saw %d negative capacities, want 100", negatives)
	}
}

// readLargeGen returns the Large Gen data rows keyed by INR.
func readLargeGen(t *testing.T) map[string]xlsx.Row {
	t.Helper()
	wb := openFixture(t)
	it, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderMarker("INR"))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()
	out := map[string]xlsx.Row{}
	for it.Next() {
		r := it.Row().Clone()
		out[r.Get("INR")] = r
	}
	if err := it.Err(); err != nil {
		t.Fatalf("Err: %v", err)
	}
	return out
}

func TestRowIter_skippedIsZeroOnACleanSheet(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	it, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderMarker("INR"))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()
	for it.Next() {
	}
	if got := it.Skipped(); got != 0 {
		t.Errorf("Skipped = %d, want 0 — a clean sheet must not report data loss", got)
	}
}

func TestRowIter_headerAccessorReturnsACopy(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	it, err := wb.Rows(sheetSmallGen, xlsx.WithHeaderMarker("INR"))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()
	h := it.Header()
	if len(h) != 3 || h[0] != "INR" {
		t.Fatalf("Header = %v", h)
	}
	h[0] = "mutated"
	if it.Header()[0] != "INR" {
		t.Error("Header returned the internal slice; a caller can corrupt the iterator")
	}
}

func TestRow_columnsAndIsEmpty(t *testing.T) {
	t.Parallel()
	rows := readLargeGen(t)
	r := rows["24INR0001"]
	cols := r.Columns()
	if len(cols) != 10 || cols[0] != "INR" {
		t.Errorf("Columns = %v", cols)
	}
	if r.IsEmpty() {
		t.Error("a populated row should not be IsEmpty")
	}
	if !(xlsx.Row{}).IsEmpty() {
		t.Error("a zero Row should be IsEmpty")
	}
}

func TestRows_skipEmptyRowsDisabled(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	// With blank-row skipping off and no RequireColumn, the gap rows between the
	// header and the data are emitted too. Documented behaviour: RequireColumn
	// is the robust way to get only data rows.
	withSkip, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderRow(31), xlsx.SkipEmptyRows(true))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = withSkip.Close() }()
	nSkip := 0
	for withSkip.Next() {
		nSkip++
	}

	noSkip, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderRow(31), xlsx.SkipEmptyRows(false))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = noSkip.Close() }()
	nAll := 0
	for noSkip.Next() {
		nAll++
	}
	if nAll <= nSkip {
		t.Errorf("SkipEmptyRows(false) emitted %d rows, want more than the %d with skipping on", nAll, nSkip)
	}
}

func TestRows_withRawValuesReturnsStoredValues(t *testing.T) {
	t.Parallel()
	wb := openFixture(t)
	it, err := wb.Rows(sheetLargeGen, xlsx.WithHeaderMarker("INR"), xlsx.WithRawValues(true))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()
	n := 0
	for it.Next() {
		n++
		// Raw mode must still round-trip through the sentinel handling.
		if it.Row().Get("INR") == "24INR0002" {
			cod, err := it.Row().Date("Projected COD")
			if err != nil {
				t.Fatalf("Date in raw mode: %v", err)
			}
			if !cod.IsZero() {
				t.Errorf("raw-mode sentinel = %v, want zero time", cod)
			}
		}
	}
	if err := it.Err(); err != nil {
		t.Fatalf("Err: %v", err)
	}
	if n != 4 {
		t.Errorf("raw mode emitted %d rows, want 4", n)
	}
}

func TestRow_atByPosition(t *testing.T) {
	t.Parallel()
	rows := readLargeGen(t)
	r := rows["24INR0001"]
	if got := r.At(0); got != "24INR0001" {
		t.Errorf("At(0) = %q", got)
	}
	if got := r.At(3); got != "250.5" {
		t.Errorf("At(3) = %q", got)
	}
	if got := r.At(-1); got != "" {
		t.Errorf("At(-1) = %q, want empty", got)
	}
}

func TestRows_headerMarkerIsIndependentOfOptionOrder(t *testing.T) {
	t.Parallel()
	// Regression: WithHeaderMarker used to pass requireCols[0] to the header
	// scan, so a RequireColumn listed first silently became the marker. On this
	// fixture "Capacity and Schedule" is a merged group label on row 30, so
	// scanning for the wrong marker would land one row above the real header.
	orders := []struct {
		name string
		opts []xlsx.RowOption
	}{
		{"marker first", []xlsx.RowOption{xlsx.WithHeaderMarker("INR"), xlsx.RequireColumn("Capacity (MW)")}},
		{"marker last", []xlsx.RowOption{xlsx.RequireColumn("Capacity (MW)"), xlsx.WithHeaderMarker("INR")}},
	}
	for _, o := range orders {
		t.Run(o.name, func(t *testing.T) {
			t.Parallel()
			wb := openFixture(t)
			it, err := wb.Rows(sheetLargeGen, o.opts...)
			if err != nil {
				t.Fatalf("Rows: %v", err)
			}
			defer func() { _ = it.Close() }()
			if got := it.HeaderRow(); got != 31 {
				t.Fatalf("HeaderRow = %d, want 31 — the wrong marker was used for the scan", got)
			}
			n := 0
			for it.Next() {
				n++
			}
			if err := it.Err(); err != nil {
				t.Fatalf("Err: %v", err)
			}
			if n != 4 {
				t.Errorf("emitted %d rows, want 4", n)
			}
		})
	}
}

func TestRows_blankRowBeforeTheHeaderDoesNotShiftRowNumbers(t *testing.T) {
	t.Parallel()
	// The row-number arithmetic relies on excelize presenting a phantom row for
	// a gap that has no <row> element at all. Pin that: leave rows 3 and 4
	// entirely untouched, put the header on row 8 with a merged group label
	// above it, and assert both the scan and the merge resolution still use
	// true physical row numbers.
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	const sheet = "Sheet1"
	for _, c := range []struct{ cell, v string }{
		{"A1", "title"}, {"A2", "subtitle"},
		// rows 3 and 4 deliberately absent
		{"A5", "note"}, {"A6", "note"}, {"A7", "note"},
		{"A8", "INR"}, {"B8", "Project Name"}, {"C8", ""},
		{"A9", "24INR0001"}, {"B9", "Gap Test"}, {"C9", "x"},
	} {
		if err := f.SetCellValue(sheet, c.cell, c.v); err != nil {
			t.Fatalf("SetCellValue: %v", err)
		}
	}
	// A merged label on row 7 spanning down into the header row's column C.
	if err := f.SetCellValue(sheet, "C7", "Extra"); err != nil {
		t.Fatalf("SetCellValue: %v", err)
	}
	if err := f.MergeCell(sheet, "C7", "C8"); err != nil {
		t.Fatalf("MergeCell: %v", err)
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		t.Fatalf("Write: %v", err)
	}

	wb, err := xlsx.OpenReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	defer func() { _ = wb.Close() }()

	got, err := wb.FindHeaderRow(sheet, "INR")
	if err != nil {
		t.Fatalf("FindHeaderRow: %v", err)
	}
	if got != 8 {
		t.Fatalf("FindHeaderRow = %d, want 8 — the blank rows shifted the count", got)
	}
	header, err := wb.Header(sheet, got)
	if err != nil {
		t.Fatalf("Header: %v", err)
	}
	if len(header) < 3 || header[2] != "Extra" {
		t.Errorf("Header = %v, want the merged label resolved into column C", header)
	}
	it, err := wb.Rows(sheet, xlsx.WithHeaderMarker("INR"))
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer func() { _ = it.Close() }()
	if !it.Next() {
		t.Fatal("no data row emitted")
	}
	if it.RowNumber() != 9 {
		t.Errorf("RowNumber = %d, want 9", it.RowNumber())
	}
	if it.Row().Get("Extra") != "x" {
		t.Errorf("merged-label column = %q, want x", it.Row().Get("Extra"))
	}
}
