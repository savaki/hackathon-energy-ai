// Package htmltable extracts HTML <table> elements as rows of text.
//
// It targets search-result pages like PUCT's filing search, which return their
// results as a table and offer no API. Three things make that harder than
// walking <tr> elements:
//
//   - colspan and rowspan. A header cell spanning two columns, or a docket
//     number spanning three rows, shifts every cell after it. Reading cells
//     positionally without expanding the spans silently misaligns whole
//     columns, which is worse than failing.
//   - Markup inside cells. Values are wrapped in <a>, <b>, <span> and split by
//     <br>; the text must be flattened, not the first child taken.
//   - Whitespace. Generated HTML is full of &nbsp;, newlines and indentation
//     that are layout, not data.
//
// Parsing never fails on malformed markup: golang.org/x/net/html is a spec
// error-recovering parser, so an unclosed tag produces a tree rather than an
// error, and a page with no tables produces no tables.
//
// Usage:
//
//	tables, err := htmltable.Parse(bytes.NewReader(resp.Body))
//	if err != nil {
//	        return err
//	}
//	results, ok := htmltable.FindByHeaders(tables, "Control Number", "Filed Date")
//	if !ok {
//	        return fmt.Errorf("PUCT results table not found in %s", url)
//	}
//	for _, row := range results.RowMaps() {
//	        docket := row["Control Number"]
//	        ...
//	}
package htmltable

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// Limits on span expansion. A hostile or broken page can declare
// colspan="100000" and turn a small document into gigabytes of grid, so the
// values are clamped rather than trusted.
const (
	// MaxSpan is the largest colspan or rowspan honoured.
	MaxSpan = 1000
	// MaxColumns is the widest grid built for one table.
	MaxColumns = 4096
	// MaxRows is the most rows extracted from one table.
	MaxRows = 200_000
	// MaxDocumentBytes bounds the HTML read before parsing.
	//
	// The other limits here bound the extracted grid, but html.Parse builds the
	// whole DOM first, so without a ceiling on the input a hostile page costs
	// memory long before any of them apply.
	//
	// Size it against the Lambda's memory, not against politeness: a DOM costs
	// roughly 15-20x the source bytes for markup-dense input, so this 16 MiB
	// ceiling implies a few hundred MB of peak parse memory in the worst case.
	// A filing-search result page is three orders of magnitude smaller.
	MaxDocumentBytes = 16 << 20 // 16 MiB
)

// Table is one extracted <table>.
type Table struct {
	// Header holds the column names when a header row was identified, in grid
	// column order. Nil when the table has no <thead> and no all-<th> first
	// row — in that case every row is in Rows.
	//
	// Only one row is ever taken as the header. A two-level grouped header
	// contributes its first row here and its second row to Rows as data;
	// colspan expansion means the group label is already repeated across the
	// columns it covers, so the first row alone is usually the useful one.
	Header []string
	// Rows holds the data rows. Every row is padded to the table's widest row,
	// so row[i] is the same column in every row.
	Rows [][]string
	// Caption is the <caption> text, if any. PUCT labels its result tables this
	// way, which makes it a reliable selector.
	Caption string
	// ID and Class are the table element's attributes, useful as selectors.
	ID, Class string
	// Index is the table's position in document order, counting nested tables.
	Index int
	// Depth is 0 for a top-level table and increases for nested ones.
	Depth int
}

// Width returns the number of grid columns.
func (t *Table) Width() int {
	if len(t.Header) > 0 {
		return len(t.Header)
	}
	if len(t.Rows) > 0 {
		return len(t.Rows[0])
	}
	return 0
}

// RowMaps returns the data rows keyed by header name. Returns nil when the
// table has no header. Duplicate header names are suffixed the same way
// [github.com/matt/energy-crawler/internal/parse/xlsx] suffixes them, so no
// column is lost to a collision.
func (t *Table) RowMaps() []map[string]string {
	if len(t.Header) == 0 {
		return nil
	}
	out := make([]map[string]string, 0, len(t.Rows))
	for _, row := range t.Rows {
		m := make(map[string]string, len(t.Header))
		for i, name := range t.Header {
			if i < len(row) {
				m[name] = row[i]
			} else {
				m[name] = ""
			}
		}
		out = append(out, m)
	}
	return out
}

// Column returns the values of one named column across every row, in order.
// Returns nil if the name is not in the header.
func (t *Table) Column(name string) []string {
	idx := -1
	want := field.Key(name)
	for i, h := range t.Header {
		if h == name || field.Key(h) == want {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	out := make([]string, 0, len(t.Rows))
	for _, row := range t.Rows {
		if idx < len(row) {
			out = append(out, row[idx])
		} else {
			out = append(out, "")
		}
	}
	return out
}

// Parse extracts every table in a document, in document order, including
// tables nested inside other tables' cells.
//
// Input is truncated at [MaxDocumentBytes]. It returns an error only when the
// reader itself fails; malformed HTML is recovered from, not rejected.
func Parse(r io.Reader) ([]Table, error) {
	doc, err := html.Parse(io.LimitReader(r, MaxDocumentBytes))
	if err != nil {
		return nil, fmt.Errorf("htmltable: parse: %w", err)
	}
	return ParseNode(doc), nil
}

// ParseString is [Parse] over a string.
func ParseString(s string) ([]Table, error) { return Parse(strings.NewReader(s)) }

// First returns the first table in a document. ok is false when there is none.
func First(r io.Reader) (Table, bool, error) {
	tables, err := Parse(r)
	if err != nil {
		return Table{}, false, err
	}
	if len(tables) == 0 {
		return Table{}, false, nil
	}
	return tables[0], true, nil
}

// FindByHeaders returns the first table whose header contains every named
// column. Matching is case- and whitespace-insensitive.
//
// Prefer it to indexing tables[3]: result pages grow navigation and layout
// tables between releases, and a positional selector breaks silently while a
// header-based one fails loudly.
func FindByHeaders(tables []Table, required ...string) (Table, bool) {
	for _, t := range tables {
		if len(t.Header) == 0 {
			continue
		}
		have := make(map[string]struct{}, len(t.Header))
		for _, h := range t.Header {
			have[field.Key(h)] = struct{}{}
		}
		all := true
		for _, want := range required {
			if _, ok := have[field.Key(want)]; !ok {
				all = false
				break
			}
		}
		if all {
			return t, true
		}
	}
	return Table{}, false
}

// ParseNode extracts tables from an already-parsed node tree. Use it when the
// caller has its own parse of the document and wants to avoid a second one.
func ParseNode(root *html.Node) []Table {
	var out []Table
	var walk func(n *html.Node, depth int)
	walk = func(n *html.Node, depth int) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && c.DataAtom == atom.Table {
				t := extract(c, depth)
				t.Index = len(out)
				out = append(out, t)
				// Recurse into the table so nested tables are also returned.
				walk(c, depth+1)
				continue
			}
			walk(c, depth)
		}
	}
	walk(root, 0)
	return out
}

// pending tracks a rowspan that still owes cells to the rows below it.
type pending struct {
	col   int
	rows  int // rows still owed, not counting the one just filled
	value string
}

// gridRow is one row under construction. filled marks the columns already
// claimed, which is what keeps a rowspan from being overwritten by the next
// cell in the row below it.
type gridRow struct {
	cells  []string
	filled []bool
	// cursor is the leftmost column that may still be free. Cells are placed
	// left to right and never move backwards, so carrying it between calls makes
	// nextFree amortised O(1) instead of rescanning the row for every cell —
	// which on a wide table is quadratic.
	cursor int
}

func (g *gridRow) grow(n int) {
	for len(g.cells) < n {
		g.cells = append(g.cells, "")
		g.filled = append(g.filled, false)
	}
}

// set claims a column. Out-of-range columns beyond MaxColumns are dropped
// rather than grown into, so a hostile colspan cannot balloon the grid.
func (g *gridRow) set(col int, val string) {
	if col < 0 || col >= MaxColumns {
		return
	}
	g.grow(col + 1)
	g.cells[col] = val
	g.filled[col] = true
}

// isFilled reports whether a column is already claimed this row, either by an
// earlier cell or by a rowspan carried down from a previous row.
func (g *gridRow) isFilled(col int) bool {
	return col >= 0 && col < len(g.filled) && g.filled[col]
}

// nextFree returns the first column not already claimed this row.
func (g *gridRow) nextFree() int {
	for g.cursor < len(g.filled) && g.filled[g.cursor] {
		g.cursor++
	}
	return g.cursor
}

// extract builds the grid for one <table> element.
//
// The algorithm is the standard one: walk rows in order, and for each row first
// place the cells owed by rowspans started above, then place this row's own
// cells in the next unclaimed columns, expanding colspan by repeating the
// value.
//
// Two deliberate departures from the browser grid model. A <tr> with no cells
// at all is layout, not data, so it is dropped and does not consume a row of
// any rowspan's budget. And a rowspan that still owes rows when the last <tr>
// is reached has those rows emitted rather than discarded, so a truncated table
// does not lose the spanned value.
//
// Repeating rather than blanking is deliberate. A docket number in a cell with
// rowspan=3 applies to all three rows; blanking two of them would silently drop
// the key from those records, which is exactly the kind of corruption that
// looks plausible enough to ship.
func extract(table *html.Node, depth int) Table {
	t := Table{Depth: depth}
	t.ID = attr(table, "id")
	t.Class = attr(table, "class")

	var (
		grid     [][]string
		isHeader []bool
		pend     []pending
	)

	for _, tr := range rowElements(table) {
		if len(grid) >= MaxRows {
			break
		}
		var row gridRow
		headerRow := true
		sawCell := false

		// Cells owed by rowspans started in earlier rows come first: they hold
		// the leftmost columns and everything else shifts right of them.
		//
		// The decremented list is built but NOT committed yet. A <tr> with no
		// cells at all — a spacer row, common in legacy table markup — must not
		// consume a row of a rowspan's budget, or the spanned value is dropped
		// from the row it was supposed to cover.
		var carried []pending
		for _, p := range pend {
			row.set(p.col, p.value)
			if p.rows > 1 {
				p.rows--
				carried = append(carried, p)
			}
		}

		var started []pending
		for _, cell := range cellElements(tr) {
			sawCell = true
			if cell.DataAtom != atom.Th {
				headerRow = false
			}
			val := Text(cell)
			colspan := span(cell, "colspan")
			rowspan := span(cell, "rowspan")

			col := row.nextFree()
			if col >= MaxColumns {
				break
			}
			for i := range colspan {
				at := col + i
				// Stop at a column a rowspan already owns rather than
				// overwriting it: in a table where a colspan and a rowspan
				// overlap, clobbering silently destroys the spanned value.
				if at >= MaxColumns || row.isFilled(at) {
					break
				}
				row.set(at, val)
				if rowspan > 1 {
					started = append(started, pending{col: at, rows: rowspan - 1, value: val})
				}
			}
		}
		if !sawCell {
			// Nothing emitted, so nothing was owed: leave pend as it was.
			continue
		}
		pend = append(carried, started...)
		grid = append(grid, row.cells)
		isHeader = append(isHeader, headerRow)
	}

	// A rowspan can outlive the last <tr> in a malformed table. Emit the rows it
	// still owes rather than losing the values.
	for len(pend) > 0 && len(grid) < MaxRows {
		var row gridRow
		var still []pending
		for _, p := range pend {
			row.set(p.col, p.value)
			if p.rows > 1 {
				p.rows--
				still = append(still, p)
			}
		}
		pend = still
		grid = append(grid, row.cells)
		isHeader = append(isHeader, false)
	}

	// Pad every row to the widest, so column i means the same thing in all of
	// them and RowMaps cannot mis-key a short row.
	width := 0
	for _, r := range grid {
		width = max(width, len(r))
	}
	for i := range grid {
		for len(grid[i]) < width {
			grid[i] = append(grid[i], "")
		}
	}

	// A header row is the first row of a <thead>, or a leading row made
	// entirely of <th>. Anything else and the table has no header.
	headIdx := headerRowIndex(table, grid, isHeader)
	if headIdx >= 0 {
		t.Header = dedupe(grid[headIdx])
		t.Rows = append(t.Rows, grid[headIdx+1:]...)
	} else {
		t.Rows = grid
	}
	t.Caption = captionText(table)
	return t
}

// headerRowIndex returns the grid index of the header row, or -1.
func headerRowIndex(table *html.Node, grid [][]string, isHeader []bool) int {
	if len(grid) == 0 {
		return -1
	}
	// A <thead> is authoritative when present.
	if hasTHead(table) && isNonEmpty(grid[0]) {
		return 0
	}
	if isHeader[0] && isNonEmpty(grid[0]) {
		return 0
	}
	return -1
}

func isNonEmpty(row []string) bool {
	for _, c := range row {
		if c != "" {
			return true
		}
	}
	return false
}

func hasTHead(table *html.Node) bool {
	for c := table.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.DataAtom == atom.Thead {
			return true
		}
	}
	return false
}

// dedupe gives every header a non-empty, unique name, matching the xlsx
// package's rules so the two feel the same to a source implementer.
func dedupe(names []string) []string {
	out := make([]string, len(names))
	seen := make(map[string]int, len(names))
	for i, n := range names {
		name := field.Norm(n)
		if name == "" {
			name = fmt.Sprintf("Column %d", i+1)
		}
		key := field.Key(name)
		if c := seen[key]; c > 0 {
			seen[key] = c + 1
			name = fmt.Sprintf("%s (%d)", name, c+1)
		} else {
			seen[key] = 1
		}
		out[i] = name
	}
	return out
}

// rowElements returns the <tr> descendants of a table that belong to it,
// skipping any inside a nested table.
func rowElements(table *html.Node) []*html.Node {
	var out []*html.Node
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			switch c.DataAtom {
			case atom.Table:
				continue // belongs to the nested table
			case atom.Tr:
				out = append(out, c)
			default:
				walk(c) // thead, tbody, tfoot, or stray wrappers
			}
		}
	}
	walk(table)
	return out
}

// cellElements returns the <td>/<th> children of a row, skipping cells that
// belong to a table nested inside this one.
func cellElements(tr *html.Node) []*html.Node {
	var out []*html.Node
	for c := tr.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && (c.DataAtom == atom.Td || c.DataAtom == atom.Th) {
			out = append(out, c)
		}
	}
	return out
}

// span reads a colspan/rowspan attribute, clamped to [1, MaxSpan]. A missing,
// non-numeric or negative value is 1.
//
// rowspan="0" is treated as 1. HTML5 defines it as "span to the end of the
// enclosing table section", which browsers implement; this is a deliberate
// simplification, because honouring it would let one attribute on a hostile
// page claim every remaining row. No source in scope emits it. colspan="0" is
// invalid per spec and does fall back to 1 in browsers.
func span(n *html.Node, name string) int {
	v := attr(n, name)
	if v == "" {
		return 1
	}
	i, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || i < 1 {
		return 1
	}
	return min(i, MaxSpan)
}

func attr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, name) {
			return a.Val
		}
	}
	return ""
}

func captionText(table *html.Node) string {
	for c := table.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.DataAtom == atom.Caption {
			return Text(c)
		}
	}
	return ""
}

// Text flattens a node's descendants to normalised text.
//
// Nested markup is walked, <script> and <style> content is dropped, <br> and
// block-level boundaries become spaces so "Line1<br>Line2" does not become
// "Line1Line2", and &nbsp; (U+00A0) collapses to an ordinary space along with
// all other whitespace runs.
//
// Exported because a caller that has already parsed the document sometimes
// needs the same normalisation on a non-table node.
func Text(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			sb.WriteString(n.Data)
			return
		case html.ElementNode:
			switch n.DataAtom {
			case atom.Script, atom.Style, atom.Noscript:
				return // markup, never content
			case atom.Br, atom.P, atom.Div, atom.Li, atom.Tr:
				sb.WriteByte(' ')
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode {
			switch n.DataAtom {
			case atom.Br, atom.P, atom.Div, atom.Li, atom.Tr:
				sb.WriteByte(' ')
			}
		}
	}
	walk(n)
	return field.Norm(sb.String())
}
