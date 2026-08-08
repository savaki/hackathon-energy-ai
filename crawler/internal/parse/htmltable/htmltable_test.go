package htmltable_test

import (
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/parse/htmltable"
)

// puctResults is the shape a PUCT filing-search result page returns: a layout
// table wrapping the real one, a two-row header with a colspan group label,
// values wrapped in anchors and bold tags, &nbsp; padding, and a docket number
// spanning several filings via rowspan.
const puctResults = `
<html><body>
<table id="layout" class="wrapper">
 <tr><td>
  <table id="results" class="grid">
   <caption>Search Results &nbsp;(3 filings)</caption>
   <thead>
     <tr>
       <th>Control Number</th>
       <th>Filed Date</th>
       <th colspan="2">Filing Party</th>
       <th>Description</th>
     </tr>
   </thead>
   <tbody>
     <tr>
       <td rowspan="2"><a href="/d/56789">56789</a></td>
       <td>06/01/2027</td>
       <td>Acme Power,</td>
       <td>LLC</td>
       <td><b>Application</b> for a<br>CCN</td>
     </tr>
     <tr>
       <td>06/02/2027</td>
       <td>Staff</td>
       <td>&nbsp;</td>
       <td>Recommendation</td>
     </tr>
     <tr>
       <td>56790</td>
       <td>06/03/2027</td>
       <td>Oncor</td>
       <td>Electric</td>
       <td>Motion&nbsp;to&nbsp;Intervene</td>
     </tr>
   </tbody>
  </table>
 </td></tr>
</table>
</body></html>`

func parseOne(t *testing.T, s string) htmltable.Table {
	t.Helper()
	tables, err := htmltable.ParseString(s)
	if err != nil {
		t.Fatalf("ParseString: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("no tables found")
	}
	return tables[0]
}

func TestParse_colspanExpandsAcrossColumns(t *testing.T) {
	t.Parallel()
	tables, err := htmltable.ParseString(puctResults)
	if err != nil {
		t.Fatalf("ParseString: %v", err)
	}
	results, ok := htmltable.FindByHeaders(tables, "Control Number", "Filed Date")
	if !ok {
		t.Fatal("results table not found by its headers")
	}
	want := []string{"Control Number", "Filed Date", "Filing Party", "Filing Party (2)", "Description"}
	if len(results.Header) != len(want) {
		t.Fatalf("Header = %v, want %v", results.Header, want)
	}
	for i := range want {
		if results.Header[i] != want[i] {
			t.Errorf("Header[%d] = %q, want %q", i, results.Header[i], want[i])
		}
	}
	if results.Width() != 5 {
		t.Errorf("Width = %d, want 5 — the colspan=2 header did not occupy two columns", results.Width())
	}
}

func TestParse_rowspanRepeatsDownRowsAndShiftsLaterColumns(t *testing.T) {
	t.Parallel()
	tables, _ := htmltable.ParseString(puctResults)
	results, ok := htmltable.FindByHeaders(tables, "Control Number")
	if !ok {
		t.Fatal("results table not found")
	}
	rows := results.RowMaps()
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3: %v", len(rows), rows)
	}
	// The rowspan=2 docket applies to both of its rows.
	if got := rows[0]["Control Number"]; got != "56789" {
		t.Errorf("row 0 Control Number = %q, want 56789", got)
	}
	if got := rows[1]["Control Number"]; got != "56789" {
		t.Errorf("row 1 Control Number = %q, want 56789 — the rowspan did not carry down", got)
	}
	if got := rows[2]["Control Number"]; got != "56790" {
		t.Errorf("row 2 Control Number = %q, want 56790", got)
	}
	// Row 1 has only four <td> because the first column is owed by the
	// rowspan; every later column must still line up.
	if got := rows[1]["Filed Date"]; got != "06/02/2027" {
		t.Errorf("row 1 Filed Date = %q, want 06/02/2027 — columns shifted under the rowspan", got)
	}
	if got := rows[1]["Description"]; got != "Recommendation" {
		t.Errorf("row 1 Description = %q, want Recommendation", got)
	}
	if got := rows[2]["Description"]; got != "Motion to Intervene" {
		t.Errorf("row 2 Description = %q", got)
	}
}

func TestParse_nestedMarkupInsideCellsIsFlattened(t *testing.T) {
	t.Parallel()
	tables, _ := htmltable.ParseString(puctResults)
	results, _ := htmltable.FindByHeaders(tables, "Control Number")
	rows := results.RowMaps()
	// <b>Application</b> for a<br>CCN
	if got, want := rows[0]["Description"], "Application for a CCN"; got != want {
		t.Errorf("Description = %q, want %q — <b> and <br> were not flattened", got, want)
	}
	// An anchor around the value yields the anchor text, not empty.
	if got := rows[0]["Control Number"]; got != "56789" {
		t.Errorf("anchored value = %q, want 56789", got)
	}
}

func TestParse_nbspAndWhitespaceNormalised(t *testing.T) {
	t.Parallel()
	tables, _ := htmltable.ParseString(puctResults)
	results, _ := htmltable.FindByHeaders(tables, "Control Number")
	rows := results.RowMaps()
	// A cell that is only &nbsp; is empty data, not a space.
	if got := rows[1]["Filing Party (2)"]; got != "" {
		t.Errorf("nbsp-only cell = %q, want empty", got)
	}
	// &nbsp; between words becomes an ordinary single space.
	if got := rows[2]["Description"]; strings.Contains(got, " ") {
		t.Errorf("Description %q still contains a non-breaking space", got)
	}
	if got, want := results.Caption, "Search Results (3 filings)"; got != want {
		t.Errorf("Caption = %q, want %q", got, want)
	}
}

func TestParse_nestedTablesAreReturnedSeparately(t *testing.T) {
	t.Parallel()
	tables, err := htmltable.ParseString(puctResults)
	if err != nil {
		t.Fatalf("ParseString: %v", err)
	}
	if len(tables) != 2 {
		t.Fatalf("got %d tables, want 2 (layout wrapper plus results)", len(tables))
	}
	if tables[0].ID != "layout" || tables[1].ID != "results" {
		t.Errorf("ids = %q, %q; want layout, results", tables[0].ID, tables[1].ID)
	}
	if tables[0].Depth != 0 || tables[1].Depth != 1 {
		t.Errorf("depths = %d, %d; want 0, 1", tables[0].Depth, tables[1].Depth)
	}
	if tables[1].Class != "grid" {
		t.Errorf("Class = %q, want grid", tables[1].Class)
	}
	if tables[0].Index != 0 || tables[1].Index != 1 {
		t.Errorf("indices = %d, %d", tables[0].Index, tables[1].Index)
	}
	// The wrapper's single cell must not swallow the inner table's rows as its
	// own; it has one row of one cell.
	if len(tables[0].Rows) != 1 {
		t.Errorf("wrapper has %d rows, want 1", len(tables[0].Rows))
	}
}

func TestParse_headerDetection(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		html       string
		wantHeader []string
		wantRows   int
	}{
		{
			name:       "thead is authoritative",
			html:       `<table><thead><tr><td>A</td><td>B</td></tr></thead><tbody><tr><td>1</td><td>2</td></tr></tbody></table>`,
			wantHeader: []string{"A", "B"},
			wantRows:   1,
		},
		{
			name:       "all-th first row",
			html:       `<table><tr><th>A</th><th>B</th></tr><tr><td>1</td><td>2</td></tr></table>`,
			wantHeader: []string{"A", "B"},
			wantRows:   1,
		},
		{
			name:       "mixed first row is data, not a header",
			html:       `<table><tr><th>A</th><td>1</td></tr><tr><td>B</td><td>2</td></tr></table>`,
			wantHeader: nil,
			wantRows:   2,
		},
		{
			name:       "no header at all",
			html:       `<table><tr><td>1</td><td>2</td></tr></table>`,
			wantHeader: nil,
			wantRows:   1,
		},
		{
			name:       "blank header cells get positional names",
			html:       `<table><tr><th>A</th><th></th><th>A</th></tr><tr><td>1</td><td>2</td><td>3</td></tr></table>`,
			wantHeader: []string{"A", "Column 2", "A (2)"},
			wantRows:   1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := parseOne(t, tt.html)
			if len(got.Header) != len(tt.wantHeader) {
				t.Fatalf("Header = %v, want %v", got.Header, tt.wantHeader)
			}
			for i := range tt.wantHeader {
				if got.Header[i] != tt.wantHeader[i] {
					t.Errorf("Header[%d] = %q, want %q", i, got.Header[i], tt.wantHeader[i])
				}
			}
			if len(got.Rows) != tt.wantRows {
				t.Errorf("got %d rows, want %d: %v", len(got.Rows), tt.wantRows, got.Rows)
			}
		})
	}
}

func TestParse_rowspanAcrossThreeRows(t *testing.T) {
	t.Parallel()
	const in = `<table>
	<tr><th>Key</th><th>Item</th></tr>
	<tr><td rowspan="3">D-1</td><td>a</td></tr>
	<tr><td>b</td></tr>
	<tr><td>c</td></tr>
	<tr><td>D-2</td><td>d</td></tr>
	</table>`
	got := parseOne(t, in)
	want := [][2]string{{"D-1", "a"}, {"D-1", "b"}, {"D-1", "c"}, {"D-2", "d"}}
	if len(got.Rows) != len(want) {
		t.Fatalf("rows = %v, want %d rows", got.Rows, len(want))
	}
	for i, w := range want {
		if got.Rows[i][0] != w[0] || got.Rows[i][1] != w[1] {
			t.Errorf("row %d = %v, want %v", i, got.Rows[i], w)
		}
	}
}

func TestParse_rowspanOutlivingTheLastRowIsNotLost(t *testing.T) {
	t.Parallel()
	const in = `<table><tr><td rowspan="3">X</td><td>a</td></tr></table>`
	got := parseOne(t, in)
	if len(got.Rows) != 3 {
		t.Fatalf("got %d rows, want 3: %v", len(got.Rows), got.Rows)
	}
	for i := range 3 {
		if got.Rows[i][0] != "X" {
			t.Errorf("row %d col 0 = %q, want X", i, got.Rows[i][0])
		}
	}
}

func TestParse_hostileSpansAreClamped(t *testing.T) {
	t.Parallel()
	const in = `<table><tr><td colspan="999999">boom</td><td rowspan="999999">bang</td></tr></table>`
	got := parseOne(t, in)
	if w := got.Width(); w > htmltable.MaxColumns {
		t.Errorf("Width = %d, want at most MaxColumns (%d)", w, htmltable.MaxColumns)
	}
	if len(got.Rows) > htmltable.MaxRows {
		t.Errorf("rows = %d, want at most MaxRows", len(got.Rows))
	}
	// The clamp is MaxSpan, well under MaxColumns.
	if w := got.Width(); w > htmltable.MaxSpan+1 {
		t.Errorf("Width = %d, want the span clamped to %d", w, htmltable.MaxSpan)
	}
}

func TestParse_malformedHTMLDoesNotError(t *testing.T) {
	t.Parallel()
	tests := []string{
		`<table><tr><td>unclosed`,
		`<table><tr><td>a</td></tr>`,
		`<table>`,
		`<table></table>`,
		`<td>orphan cell</td>`,
		`<html><body><p>no tables here</p></body></html>`,
		``,
		`<table><tr><td colspan="abc">x</td><td rowspan="-5">y</td></tr></table>`,
		`<table><tr><td colspan="0">zero</td></tr></table>`,
	}
	for _, in := range tests {
		tables, err := htmltable.ParseString(in)
		if err != nil {
			t.Errorf("ParseString(%q) errored: %v", in, err)
		}
		for _, tbl := range tables {
			_ = tbl.RowMaps()
			_ = tbl.Width()
		}
	}
}

func TestParse_scriptAndStyleContentExcluded(t *testing.T) {
	t.Parallel()
	const in = `<table><tr><td>value<script>var x = "junk";</script><style>td{color:red}</style></td></tr></table>`
	got := parseOne(t, in)
	if got.Rows[0][0] != "value" {
		t.Errorf("cell = %q, want %q — script/style leaked into the text", got.Rows[0][0], "value")
	}
}

func TestTable_columnAndRowMaps(t *testing.T) {
	t.Parallel()
	tables, _ := htmltable.ParseString(puctResults)
	results, _ := htmltable.FindByHeaders(tables, "Control Number")
	col := results.Column("Filed Date")
	want := []string{"06/01/2027", "06/02/2027", "06/03/2027"}
	if len(col) != len(want) {
		t.Fatalf("Column = %v, want %v", col, want)
	}
	for i := range want {
		if col[i] != want[i] {
			t.Errorf("Column[%d] = %q, want %q", i, col[i], want[i])
		}
	}
	// Lookup is case- and whitespace-insensitive.
	if got := results.Column("  filed date "); len(got) != 3 {
		t.Errorf("lenient Column lookup returned %v", got)
	}
	if got := results.Column("No Such Column"); got != nil {
		t.Errorf("absent Column = %v, want nil", got)
	}
	// A headerless table has no RowMaps.
	headerless := parseOne(t, `<table><tr><td>1</td></tr></table>`)
	if headerless.RowMaps() != nil {
		t.Error("a headerless table should not produce RowMaps")
	}
}

func TestFindByHeaders_missingColumnIsNotAMatch(t *testing.T) {
	t.Parallel()
	tables, _ := htmltable.ParseString(puctResults)
	if _, ok := htmltable.FindByHeaders(tables, "Control Number", "Nonexistent"); ok {
		t.Error("FindByHeaders matched a table missing a required column")
	}
	if _, ok := htmltable.FindByHeaders(nil, "anything"); ok {
		t.Error("FindByHeaders matched in an empty slice")
	}
	// Lenient on case and spacing.
	if _, ok := htmltable.FindByHeaders(tables, "control number", " FILED DATE "); !ok {
		t.Error("FindByHeaders should match case- and whitespace-insensitively")
	}
}

func TestFirst(t *testing.T) {
	t.Parallel()
	got, ok, err := htmltable.First(strings.NewReader(puctResults))
	if err != nil || !ok {
		t.Fatalf("First = %v, %v, %v", got, ok, err)
	}
	if got.ID != "layout" {
		t.Errorf("First returned %q, want the outermost table", got.ID)
	}
	if _, ok, err := htmltable.First(strings.NewReader("<p>nothing</p>")); err != nil || ok {
		t.Errorf("First on a table-less page = %v, %v", ok, err)
	}
}

func TestParse_tbodyTfootAndImplicitStructure(t *testing.T) {
	t.Parallel()
	const in = `<table>
	<thead><tr><th>A</th></tr></thead>
	<tbody><tr><td>1</td></tr></tbody>
	<tfoot><tr><td>total</td></tr></tfoot>
	</table>`
	got := parseOne(t, in)
	if len(got.Header) != 1 || got.Header[0] != "A" {
		t.Errorf("Header = %v", got.Header)
	}
	if len(got.Rows) != 2 {
		t.Fatalf("rows = %v, want the tbody row and the tfoot row", got.Rows)
	}
	if got.Rows[1][0] != "total" {
		t.Errorf("tfoot row = %v", got.Rows[1])
	}
}

func TestParse_shortRowsArePaddedToTheWidest(t *testing.T) {
	t.Parallel()
	const in = `<table><tr><th>A</th><th>B</th><th>C</th></tr><tr><td>1</td></tr></table>`
	got := parseOne(t, in)
	if len(got.Rows) != 1 || len(got.Rows[0]) != 3 {
		t.Fatalf("row = %v, want padding to 3 columns", got.Rows)
	}
	m := got.RowMaps()[0]
	if m["C"] != "" {
		t.Errorf("padded cell = %q, want empty", m["C"])
	}
}

func FuzzParse_neverPanics(f *testing.F) {
	f.Add(puctResults)
	f.Add(`<table><tr><td colspan="9">x`)
	f.Add(`<table><tr><td rowspan="9">x</td></tr></table>`)
	f.Add(`<table>`)
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 1<<16 {
			t.Skip()
		}
		tables, err := htmltable.ParseString(s)
		if err != nil {
			return
		}
		for _, tbl := range tables {
			for _, m := range tbl.RowMaps() {
				_ = m
			}
			_ = tbl.Width()
			_ = tbl.Column("anything")
		}
	})
}

func TestParse_rowspanInAMiddleColumnKeepsLaterColumnsAligned(t *testing.T) {
	t.Parallel()
	// The hard case for the grid: the spanned column is neither first nor last,
	// so the row below has fewer <td> than the table has columns and every cell
	// after the spanned one must shift right past it.
	const in = `<table>
	<tr><th>A</th><th>B</th><th>C</th></tr>
	<tr><td>a1</td><td rowspan="2">SPAN</td><td>c1</td></tr>
	<tr><td>a2</td><td>c2</td></tr>
	<tr><td>a3</td><td>b3</td><td>c3</td></tr>
	</table>`
	got := parseOne(t, in)
	want := [][]string{
		{"a1", "SPAN", "c1"},
		{"a2", "SPAN", "c2"},
		{"a3", "b3", "c3"},
	}
	if len(got.Rows) != len(want) {
		t.Fatalf("rows = %v, want %v", got.Rows, want)
	}
	for i := range want {
		for j := range want[i] {
			if got.Rows[i][j] != want[i][j] {
				t.Errorf("row %d col %d = %q, want %q (full row %v)", i, j, got.Rows[i][j], want[i][j], got.Rows[i])
			}
		}
	}
}

func TestParse_overlappingRowspansInSeparateColumns(t *testing.T) {
	t.Parallel()
	// Two rowspans of different lengths, starting in different rows and columns,
	// overlapping in the middle. Every free slot must still be filled in order.
	const in = `<table>
	<tr><td rowspan="3">L</td><td>x1</td><td>y1</td></tr>
	<tr><td rowspan="2">M</td><td>y2</td></tr>
	<tr><td>y3</td></tr>
	<tr><td>a</td><td>b</td><td>c</td></tr>
	</table>`
	got := parseOne(t, in)
	want := [][]string{
		{"L", "x1", "y1"},
		{"L", "M", "y2"},
		{"L", "M", "y3"},
		{"a", "b", "c"},
	}
	if len(got.Rows) != len(want) {
		t.Fatalf("rows = %v, want %v", got.Rows, want)
	}
	for i := range want {
		for j := range want[i] {
			if got.Rows[i][j] != want[i][j] {
				t.Errorf("row %d = %v, want %v", i, got.Rows[i], want[i])
				break
			}
		}
	}
}

func TestParse_colspanAndRowspanOnTheSameCell(t *testing.T) {
	t.Parallel()
	const in = `<table>
	<tr><td rowspan="2" colspan="2">BIG</td><td>x</td></tr>
	<tr><td>y</td></tr>
	</table>`
	got := parseOne(t, in)
	want := [][]string{
		{"BIG", "BIG", "x"},
		{"BIG", "BIG", "y"},
	}
	if len(got.Rows) != 2 {
		t.Fatalf("rows = %v", got.Rows)
	}
	for i := range want {
		for j := range want[i] {
			if got.Rows[i][j] != want[i][j] {
				t.Errorf("row %d = %v, want %v", i, got.Rows[i], want[i])
				break
			}
		}
	}
}

func TestParse_emptyRowDoesNotConsumeRowspanBudget(t *testing.T) {
	t.Parallel()
	// Regression: a spacer <tr> with no cells used to decrement the rowspan
	// countdown without emitting a row, so the spanned value was silently
	// dropped from the row it was meant to cover.
	const in = `<table>
	<tr><td rowspan="3">A</td><td>x</td></tr>
	<tr></tr>
	<tr></tr>
	<tr><td>y</td></tr>
	</table>`
	got := parseOne(t, in)
	// The empty <tr> rows are dropped and consume no budget, so "y" is the
	// second emitted row and still carries A. Before the fix it read ["y", ""].
	if len(got.Rows) < 2 {
		t.Fatalf("rows = %v, want at least 2", got.Rows)
	}
	if got.Rows[0][0] != "A" || got.Rows[0][1] != "x" {
		t.Errorf("row 0 = %v, want [A x]", got.Rows[0])
	}
	if got.Rows[1][0] != "A" {
		t.Fatalf("row 1 = %v, want the rowspan value A to still cover it", got.Rows[1])
	}
	if got.Rows[1][1] != "y" {
		t.Errorf("row 1 = %v, want [A y]", got.Rows[1])
	}
	// Every emitted row is covered by the span for as long as it was declared.
	for i, r := range got.Rows {
		if r[0] != "A" {
			t.Errorf("row %d col 0 = %q, want A", i, r[0])
		}
	}
}

func TestParse_colspanDoesNotOverwriteAColumnHeldByARowspan(t *testing.T) {
	t.Parallel()
	// Regression: the colspan loop claimed every column in its span without
	// checking occupancy, silently destroying a value carried down by a
	// rowspan in one of those columns.
	const in = `<table>
	<tr><td rowspan="2">A</td><td>X</td><td rowspan="2">C</td></tr>
	<tr><td colspan="2">D</td></tr>
	</table>`
	got := parseOne(t, in)
	want := [][]string{
		{"A", "X", "C"},
		{"A", "D", "C"},
	}
	if len(got.Rows) != len(want) {
		t.Fatalf("rows = %v, want %v", got.Rows, want)
	}
	for i := range want {
		for j := range want[i] {
			if got.Rows[i][j] != want[i][j] {
				t.Errorf("row %d = %v, want %v (the rowspan value was clobbered)", i, got.Rows[i], want[i])
				break
			}
		}
	}
}

func TestParse_documentIsBoundedBeforeParsing(t *testing.T) {
	// A hostile page must not be parsed in full. Feed far more than the cap and
	// assert both that it returns and that peak allocation stays proportional to
	// the cap rather than to the input.
	const inputBytes = htmltable.MaxDocumentBytes * 3

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	tables, err := htmltable.Parse(io.LimitReader(&repeatReader{s: "<p>padding</p>"}, inputBytes))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	_ = tables

	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	// Generous, because a DOM costs many times its source bytes. The point is
	// that cost tracks the cap, not the 3x-larger input.
	if allocated > 40*htmltable.MaxDocumentBytes {
		t.Errorf("allocated %d bytes for a %d-byte document with a %d-byte cap; input was not bounded",
			allocated, inputBytes, htmltable.MaxDocumentBytes)
	}
}

// repeatReader yields s over and over.
type repeatReader struct {
	s   string
	pos int
}

func (r *repeatReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		p[n] = r.s[r.pos]
		r.pos = (r.pos + 1) % len(r.s)
		n++
	}
	return n, nil
}
