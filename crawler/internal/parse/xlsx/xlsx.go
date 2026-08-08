// Package xlsx streams rows out of Excel workbooks published by grid operators
// and regulators.
//
// The problem it solves is that the header row is not row 1 and is not the same
// on every sheet. In one ERCOT interconnection report the "Project Details -
// Large Gen" sheet carries a stacked header spanning rows 30 to 35 with the
// real column names on row 31 and data starting on row 36, "Project Details -
// Small Gen" has its header on row 15, and the remaining sheets on row 8. Those
// offsets move when ERCOT edits the report. Hardcoding them is the bug this
// package exists to prevent, so callers locate the header by scanning for a
// marker value they know appears in it — see [Workbook.FindHeaderRow].
//
// Everything is streamed. These workbooks are tens of megabytes and this runs
// in a memory-limited Lambda, so [Workbook.Rows] returns an iterator and never
// materialises a slice of every row.
//
// Usage:
//
//	wb, err := xlsx.OpenReader(bytes.NewReader(resp.Body))
//	if err != nil {
//	        return err
//	}
//	defer wb.Close()
//
//	const sheet = "Project Details - Large Gen"
//	headerRow, err := wb.FindHeaderRow(sheet, "INR") // NOT a hardcoded 31
//	if err != nil {
//	        return err
//	}
//	it, err := wb.Rows(sheet, xlsx.WithHeaderRow(headerRow), xlsx.RequireColumn("INR"))
//	if err != nil {
//	        return err
//	}
//	defer it.Close()
//
//	for it.Next() {
//	        row := it.Row()
//	        inr := row.Get("INR")
//	        cod, err := row.Date("Projected COD") // "1-1-1900" -> zero time
//	        if err != nil {
//	                log.Warn("bad COD", "inr", inr, "err", err)
//	        }
//	        mw, _ := row.Float("Capacity (MW)") // may legitimately be <= 0
//	        _ = cod
//	        _ = mw
//	}
//	if err := it.Err(); err != nil {
//	        return err
//	}
package xlsx

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// DefaultMaxScanRows bounds how far [Workbook.FindHeaderRow] looks for the
// marker. Generous enough for the deepest stacked header seen in the wild
// (row 31) with room to spare, small enough that a marker typo fails fast
// instead of walking a 200,000-row sheet.
const DefaultMaxScanRows = 500

// ErrHeaderNotFound is returned by [Workbook.FindHeaderRow] when the marker
// value does not appear in the scanned range. Treat it as "the publisher
// changed the report" — it is the signal a source implementer needs, and it is
// deliberately not a silent fallback to row 1.
var ErrHeaderNotFound = errors.New("xlsx: header row not found")

// ErrSheetNotFound is returned when a sheet name is not present in the
// workbook. The error text lists the sheets that do exist, because the usual
// cause is a renamed tab or a stray trailing space.
var ErrSheetNotFound = errors.New("xlsx: sheet not found")

// Workbook is an open Excel file. It is not safe for concurrent use; open one
// per goroutine, or serialise access.
type Workbook struct {
	f *excelize.File
	// mergeCache memoises the merged-cell map per sheet. Building it costs a
	// full parse of the sheet's merge list, and the header resolution path
	// would otherwise redo it for every call.
	mergeCache map[string][]excelize.MergeCell
}

// Open reads a workbook from a file path.
func Open(path string) (*Workbook, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, fmt.Errorf("xlsx: open %s: %w", path, err)
	}
	return &Workbook{f: f, mergeCache: map[string][]excelize.MergeCell{}}, nil
}

// OpenReader reads a workbook from memory or a stream. Prefer it in a crawler:
// the bytes are already in hand from the object store and writing them to a
// temp file first only doubles the I/O.
func OpenReader(r io.Reader) (*Workbook, error) {
	f, err := excelize.OpenReader(r)
	if err != nil {
		return nil, fmt.Errorf("xlsx: open reader: %w", err)
	}
	return &Workbook{f: f, mergeCache: map[string][]excelize.MergeCell{}}, nil
}

// Close releases the workbook. Always defer it: excelize may hold temporary
// files for large sheets, and a Lambda that leaks them fills /tmp within a few
// invocations.
func (w *Workbook) Close() error {
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// Sheets returns the sheet names in workbook order.
func (w *Workbook) Sheets() []string { return w.f.GetSheetList() }

// HasSheet reports whether a sheet exists, matching the name exactly.
func (w *Workbook) HasSheet(name string) bool {
	for _, s := range w.f.GetSheetList() {
		if s == name {
			return true
		}
	}
	return false
}

// FindSheet resolves a sheet name leniently: exact match first, then ignoring
// case and surrounding whitespace. Publishers rename "Project Details-Large
// Gen" to "Project Details - Large Gen" between releases, and a crawler that
// hard-fails on that loses a whole dataset for a cosmetic edit.
func (w *Workbook) FindSheet(name string) (string, bool) {
	sheets := w.f.GetSheetList()
	for _, s := range sheets {
		if s == name {
			return s, true
		}
	}
	want := field.Key(name)
	for _, s := range sheets {
		if field.Key(s) == want {
			return s, true
		}
	}
	return "", false
}

func (w *Workbook) checkSheet(sheet string) error {
	if w.HasSheet(sheet) {
		return nil
	}
	return fmt.Errorf("%w: %q (have: %s)", ErrSheetNotFound, sheet, strings.Join(w.Sheets(), ", "))
}

// ScanOptions tunes [Workbook.FindHeaderRowOpts].
type ScanOptions struct {
	// MaxScanRows limits how many rows are examined. Zero means
	// [DefaultMaxScanRows].
	MaxScanRows int
	// StartRow is the 1-based row to begin scanning from. Zero means 1. Use it
	// to find a second header block further down a sheet.
	StartRow int
	// Exact requires a byte-for-byte match of the marker. The default is a
	// whitespace-normalised, case-insensitive match, because merged header
	// cells routinely carry a trailing newline or a non-breaking space that is
	// invisible in Excel and fatal to an equality test.
	Exact bool
}

// FindHeaderRow returns the 1-based row number of the header on a sheet by
// scanning for a cell whose value is markerColumn — the name of a column the
// caller knows must exist, for example "INR" in an ERCOT interconnection
// report.
//
// This is the entry point that keeps the parser working when the publisher
// inserts a paragraph of notes above the table. Do not replace it with a
// literal row number: the header sits on row 31 of one sheet in the ERCOT
// report, row 15 of another and row 8 of the rest, and those move.
//
// Matching is whitespace-normalised and case-insensitive by default; use
// [Workbook.FindHeaderRowOpts] for exact matching or a wider scan. Returns
// [ErrHeaderNotFound] if the marker is not seen within the scan window.
func (w *Workbook) FindHeaderRow(sheet, markerColumn string) (int, error) {
	return w.FindHeaderRowOpts(sheet, markerColumn, ScanOptions{})
}

// FindHeaderRowOpts is [Workbook.FindHeaderRow] with explicit scan options.
func (w *Workbook) FindHeaderRowOpts(sheet, markerColumn string, opts ScanOptions) (int, error) {
	if err := w.checkSheet(sheet); err != nil {
		return 0, err
	}
	if strings.TrimSpace(markerColumn) == "" {
		return 0, errors.New("xlsx: FindHeaderRow: markerColumn is empty")
	}
	maxScan := opts.MaxScanRows
	if maxScan <= 0 {
		maxScan = DefaultMaxScanRows
	}
	start := opts.StartRow
	if start <= 0 {
		start = 1
	}

	rows, err := w.f.Rows(sheet)
	if err != nil {
		return 0, fmt.Errorf("xlsx: scan %q: %w", sheet, err)
	}
	defer func() { _ = rows.Close() }()

	want := markerColumn
	if !opts.Exact {
		want = field.Key(markerColumn)
	}

	// excelize's iterator yields one Next per physical row including gaps, so
	// counting calls gives the true 1-based row number without needing the
	// unexported cursor.
	rowNum := 0
	for rows.Next() {
		rowNum++
		if rowNum < start {
			continue
		}
		if rowNum >= start+maxScan {
			break
		}
		cells, err := rows.Columns()
		if err != nil {
			// A single unreadable row must not abort the scan: the header may
			// still be below it.
			continue
		}
		for _, c := range cells {
			got := c
			if !opts.Exact {
				got = field.Key(c)
			}
			if got == want {
				return rowNum, nil
			}
		}
	}
	if err := rows.Error(); err != nil {
		return 0, fmt.Errorf("xlsx: scan %q: %w", sheet, err)
	}
	return 0, fmt.Errorf("%w: marker %q not in the first %d rows of %q (from row %d)",
		ErrHeaderNotFound, markerColumn, maxScan, sheet, start)
}

// Header returns the resolved column names for a header row: merged cells are
// filled across every column they cover, whitespace is normalised, empty cells
// are given a positional placeholder ("Column D") and duplicates are suffixed
// ("Status", "Status (2)"). No returned name is ever the empty string, so a
// map keyed by these names cannot silently collapse columns together.
//
// The returned slice is indexed by zero-based column position.
func (w *Workbook) Header(sheet string, headerRow int) ([]string, error) {
	if err := w.checkSheet(sheet); err != nil {
		return nil, err
	}
	if headerRow < 1 {
		return nil, fmt.Errorf("xlsx: header row %d is not 1-based", headerRow)
	}
	raw, err := w.rowValues(sheet, headerRow)
	if err != nil {
		return nil, err
	}
	merges, err := w.mergedCells(sheet)
	if err != nil {
		return nil, err
	}
	return resolveHeader(raw, merges, headerRow), nil
}

// rowValues reads one physical row by number without materialising the sheet.
func (w *Workbook) rowValues(sheet string, rowNum int) ([]string, error) {
	rows, err := w.f.Rows(sheet)
	if err != nil {
		return nil, fmt.Errorf("xlsx: read %q row %d: %w", sheet, rowNum, err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		n++
		if n < rowNum {
			continue
		}
		cells, err := rows.Columns()
		if err != nil {
			return nil, fmt.Errorf("xlsx: read %q row %d: %w", sheet, rowNum, err)
		}
		return cells, nil
	}
	if err := rows.Error(); err != nil {
		return nil, fmt.Errorf("xlsx: read %q row %d: %w", sheet, rowNum, err)
	}
	return nil, fmt.Errorf("xlsx: %q has no row %d", sheet, rowNum)
}

func (w *Workbook) mergedCells(sheet string) ([]excelize.MergeCell, error) {
	if m, ok := w.mergeCache[sheet]; ok {
		return m, nil
	}
	m, err := w.f.GetMergeCells(sheet)
	if err != nil {
		return nil, fmt.Errorf("xlsx: merged cells of %q: %w", sheet, err)
	}
	w.mergeCache[sheet] = m
	return m, nil
}

// resolveHeader turns the raw cells of a header row into stable, unique,
// non-empty column names.
//
// Three real behaviours are handled here. A merged cell stores its value only
// in the top-left cell of the range, so every other covered column reads back
// as empty; those are filled from the anchor. A stacked header leaves genuinely
// blank columns, which get a positional name rather than "". And publishers
// duplicate names ("Status" twice, once per phase), which would otherwise
// collapse into one map key and silently drop a column.
func resolveHeader(raw []string, merges []excelize.MergeCell, headerRow int) []string {
	names := make([]string, len(raw))
	for i, c := range raw {
		names[i] = field.Norm(c)
	}

	// Fill from merge ranges that intersect this row.
	for _, m := range merges {
		startCol, startRow, endCol, endRow, rawVal, ok := mergeBounds(m)
		if !ok || headerRow < startRow || headerRow > endRow {
			continue
		}
		val := field.Norm(rawVal)
		if val == "" {
			continue
		}
		for col := startCol; col <= endCol; col++ {
			idx := col - 1
			if idx < 0 {
				continue
			}
			if idx >= len(names) {
				// The merge extends past the last populated cell of this row;
				// grow so the covered columns still get a name.
				for len(names) <= idx {
					names = append(names, "")
				}
			}
			if names[idx] == "" {
				names[idx] = val
			}
		}
	}

	// Positional placeholder for anything still blank, then de-duplicate.
	seen := make(map[string]int, len(names))
	for i := range names {
		if names[i] == "" {
			names[i] = "Column " + columnLetter(i+1)
		}
		key := field.Key(names[i])
		if n := seen[key]; n > 0 {
			seen[key] = n + 1
			names[i] = fmt.Sprintf("%s (%d)", names[i], n+1)
		} else {
			seen[key] = 1
		}
	}
	return names
}

// mergeBounds decodes a merge entry like {"B30:D31", "Project Details"} into
// 1-based coordinates and its value.
//
// It reads the underlying slice directly rather than through
// excelize.MergeCell's accessors: those index [0] and [1] and split on ":"
// without checking, so a hand-crafted or corrupt workbook can panic them. This
// package parses files downloaded from third-party websites, so it must not
// trust the shape of what it is handed.
func mergeBounds(m excelize.MergeCell) (startCol, startRow, endCol, endRow int, value string, ok bool) {
	if len(m) < 2 {
		return 0, 0, 0, 0, "", false
	}
	first, last, found := strings.Cut(m[0], ":")
	if !found {
		return 0, 0, 0, 0, "", false
	}
	c1, r1, err := excelize.CellNameToCoordinates(first)
	if err != nil {
		return 0, 0, 0, 0, "", false
	}
	c2, r2, err := excelize.CellNameToCoordinates(last)
	if err != nil {
		return 0, 0, 0, 0, "", false
	}
	if c2 < c1 {
		c1, c2 = c2, c1
	}
	if r2 < r1 {
		r1, r2 = r2, r1
	}
	return c1, r1, c2, r2, m[1], true
}

// columnLetter returns the Excel column name for a 1-based index (1 -> "A").
func columnLetter(col int) string {
	name, err := excelize.ColumnNumberToName(col)
	if err != nil {
		return fmt.Sprintf("%d", col)
	}
	return name
}

// RowOptions configures [Workbook.Rows]. Build it with the With* helpers rather
// than by hand so new options do not break call sites.
type RowOptions struct {
	headerRow    int
	headerMarker string
	dataStartRow int
	requireCols  []string
	skipEmpty    bool
	maxRows      int
	rawValues    bool
}

// RowOption configures a row iterator.
type RowOption func(*RowOptions)

// WithHeaderRow sets the 1-based header row. It is required unless
// [WithHeaderMarker] is used.
func WithHeaderRow(row int) RowOption {
	return func(o *RowOptions) { o.headerRow = row }
}

// WithDataStartRow forces the first data row. Use it only when the sub-header
// block cannot be identified by a required column; [RequireColumn] is the more
// robust choice because it survives the publisher adding another units row.
func WithDataStartRow(row int) RowOption {
	return func(o *RowOptions) { o.dataStartRow = row }
}

// RequireColumn skips any row whose value in the named column is blank.
//
// This is how the gap between the header and the data is handled: in the ERCOT
// large-gen sheet the header is on row 31 but rows 32 to 35 are continuation
// and units labels, and every one of them is blank in the "INR" column, while
// every real project row has an INR. Passing RequireColumn("INR") therefore
// yields exactly the data rows without anyone hardcoding "data starts at 36".
//
// Multiple calls accumulate; a row must be non-blank in all of them.
func RequireColumn(name string) RowOption {
	return func(o *RowOptions) { o.requireCols = append(o.requireCols, name) }
}

// SkipEmptyRows controls whether rows with no non-blank cell are skipped.
// Default true.
func SkipEmptyRows(skip bool) RowOption {
	return func(o *RowOptions) { o.skipEmpty = skip }
}

// WithMaxRows stops iteration after n data rows. Zero means unlimited. Useful
// for a sampling job that only needs to see the shape of a new report.
func WithMaxRows(n int) RowOption {
	return func(o *RowOptions) { o.maxRows = n }
}

// WithRawValues returns cell values as stored rather than as displayed —
// dates come back as Excel serial numbers and numbers without their format.
// [Row.Date] understands both, so this is mainly useful when a publisher's
// display format is lossy (a date formatted as "Jun-27" loses the day).
func WithRawValues(raw bool) RowOption {
	return func(o *RowOptions) { o.rawValues = raw }
}

// WithHeaderMarker locates the header by scanning for a marker value, the same
// way [Workbook.FindHeaderRow] does, and requires that column to be non-blank
// on every emitted row. It is the one-line form of the common case.
func WithHeaderMarker(marker string) RowOption {
	return func(o *RowOptions) {
		o.headerRow = -1
		// Kept in its own field, not read back out of requireCols by position:
		// RequireColumn appends to that slice too, so index 0 depends on the
		// order the options happen to be passed in. Scanning for the wrong
		// marker would silently find the wrong header row, which is the exact
		// failure this package exists to prevent.
		o.headerMarker = marker
		o.requireCols = append(o.requireCols, marker)
	}
}

// Rows returns a streaming iterator over the data rows of a sheet.
//
// Rows before and including the header row are skipped, as are blank rows and
// any row failing a [RequireColumn] check. The iterator holds one row at a
// time; nothing proportional to the sheet size is retained.
//
// The caller must Close the iterator.
func (w *Workbook) Rows(sheet string, opts ...RowOption) (*RowIter, error) {
	if err := w.checkSheet(sheet); err != nil {
		return nil, err
	}
	o := RowOptions{skipEmpty: true}
	for _, fn := range opts {
		fn(&o)
	}
	if o.headerRow == -1 {
		if strings.TrimSpace(o.headerMarker) == "" {
			return nil, errors.New("xlsx: WithHeaderMarker requires a marker value")
		}
		row, err := w.FindHeaderRow(sheet, o.headerMarker)
		if err != nil {
			return nil, err
		}
		o.headerRow = row
	}
	if o.headerRow < 1 {
		return nil, errors.New("xlsx: Rows: a header row is required; use WithHeaderRow or WithHeaderMarker")
	}
	if o.dataStartRow == 0 {
		o.dataStartRow = o.headerRow + 1
	}
	if o.dataStartRow <= o.headerRow {
		return nil, fmt.Errorf("xlsx: data start row %d must be below header row %d", o.dataStartRow, o.headerRow)
	}

	header, err := w.Header(sheet, o.headerRow)
	if err != nil {
		return nil, err
	}
	index := make(map[string]int, len(header)*2)
	for i, name := range header {
		// Exact name wins; the normalised key is a fallback so callers can
		// write "capacity (mw)" for "Capacity (MW)".
		if _, dup := index[name]; !dup {
			index[name] = i
		}
		if k := field.Key(name); k != name {
			if _, dup := index[k]; !dup {
				index[k] = i
			}
		}
	}

	// Resolve required column names to indices once, up front, so a typo is an
	// error at construction rather than a silently empty result set.
	required := make([]int, 0, len(o.requireCols))
	for _, name := range o.requireCols {
		idx, ok := lookupIndex(index, name)
		if !ok {
			return nil, fmt.Errorf("xlsx: required column %q not in header of %q (have: %s)",
				name, sheet, strings.Join(header, ", "))
		}
		required = append(required, idx)
	}

	rows, err := w.f.Rows(sheet)
	if err != nil {
		return nil, fmt.Errorf("xlsx: rows of %q: %w", sheet, err)
	}
	it := &RowIter{
		rows:     rows,
		sheet:    sheet,
		header:   header,
		index:    index,
		required: required,
		opts:     o,
	}
	if o.rawValues {
		it.cellOpts = []excelize.Options{{RawCellValue: true}}
	}
	return it, nil
}

func lookupIndex(index map[string]int, name string) (int, bool) {
	if i, ok := index[name]; ok {
		return i, true
	}
	i, ok := index[field.Key(name)]
	return i, ok
}

// RowIter iterates the data rows of one sheet. It is not safe for concurrent
// use. The Row returned by [RowIter.Row] is only valid until the next call to
// Next; call [Row.Clone] to keep it.
type RowIter struct {
	rows     *excelize.Rows
	sheet    string
	header   []string
	index    map[string]int
	required []int
	opts     RowOptions

	rowNum  int // physical row number of the row just consumed
	emitted int
	skipped int // rows whose cells could not be decoded
	cur     Row
	cells   []string // backing array for the current row only
	err     error
	done    bool
	closed  bool
	// cellOpts is built once so the per-row hot path allocates no options slice.
	cellOpts []excelize.Options
}

// Header returns the resolved column names, in column order.
func (it *RowIter) Header() []string {
	out := make([]string, len(it.header))
	copy(out, it.header)
	return out
}

// HeaderRow returns the 1-based row the header was read from. Log it: it is the
// single most useful field when a source starts returning zero records.
func (it *RowIter) HeaderRow() int { return it.opts.headerRow }

// Next advances to the next data row, returning false at end of sheet, on
// error, or once [WithMaxRows] is reached. Check [RowIter.Err] afterwards.
func (it *RowIter) Next() bool {
	if it.done || it.err != nil {
		return false
	}
	if it.opts.maxRows > 0 && it.emitted >= it.opts.maxRows {
		it.done = true
		return false
	}
	for it.rows.Next() {
		it.rowNum++
		if it.rowNum < it.opts.dataStartRow {
			continue
		}
		cells, err := it.rows.Columns(it.cellOpts...)
		if err != nil {
			// One malformed row must not lose the rest of the sheet — but it
			// must not vanish silently either. Count it so the caller can log a
			// real number rather than wondering where the records went.
			it.skipped++
			continue
		}
		if it.opts.skipEmpty && allBlank(cells) {
			continue
		}
		if !it.satisfiesRequired(cells) {
			continue
		}
		it.cells = cells
		it.cur = Row{header: it.header, index: it.index, cells: cells, num: it.rowNum, sheet: it.sheet}
		it.emitted++
		return true
	}
	if err := it.rows.Error(); err != nil {
		it.err = fmt.Errorf("xlsx: iterate %q: %w", it.sheet, err)
	}
	it.done = true
	return false
}

func (it *RowIter) satisfiesRequired(cells []string) bool {
	for _, idx := range it.required {
		if idx >= len(cells) || field.Empty(cells[idx]) {
			return false
		}
	}
	return true
}

func allBlank(cells []string) bool {
	for _, c := range cells {
		if !field.Empty(c) {
			return false
		}
	}
	return true
}

// Row returns the current row. It is invalidated by the next call to Next.
func (it *RowIter) Row() Row { return it.cur }

// RowNumber returns the 1-based sheet row of the current row.
func (it *RowIter) RowNumber() int { return it.rowNum }

// Count returns how many data rows have been emitted so far.
func (it *RowIter) Count() int { return it.emitted }

// Skipped returns how many rows were dropped because their cells could not be
// decoded. Non-zero means data loss: log it. It does not count rows skipped
// deliberately by [SkipEmptyRows] or [RequireColumn], which are expected.
func (it *RowIter) Skipped() int { return it.skipped }

// Err returns the first error that stopped iteration, if any.
func (it *RowIter) Err() error { return it.err }

// Close releases the iterator's resources. Safe to call more than once.
func (it *RowIter) Close() error {
	if it.closed {
		return nil
	}
	it.closed = true
	it.cells = nil
	it.cur = Row{}
	return it.rows.Close()
}

// Row is one data row, addressable by column name.
//
// Reading a column that does not exist returns the zero value rather than
// panicking: government spreadsheets add and remove columns between releases,
// and a missing optional column must not take down the crawl. Use [Row.Has] to
// tell "absent" from "blank".
type Row struct {
	header []string
	index  map[string]int
	cells  []string
	num    int
	sheet  string
}

// Number returns the 1-based sheet row number this came from. Include it in
// error messages: it is what lets a human open the file and look.
func (r Row) Number() int { return r.num }

// Sheet returns the sheet name this row came from.
func (r Row) Sheet() string { return r.sheet }

// Columns returns the column names in order.
func (r Row) Columns() []string { return r.header }

// Has reports whether the column exists in the header at all, regardless of
// whether this row has a value in it.
func (r Row) Has(col string) bool {
	_, ok := lookupIndex(r.index, col)
	return ok
}

// Get returns the whitespace-normalised value of a column, or "" if the column
// is absent or the row is short. Lookup is by exact header text first, then by
// a case- and whitespace-insensitive key.
func (r Row) Get(col string) string {
	i, ok := lookupIndex(r.index, col)
	if !ok || i >= len(r.cells) {
		return ""
	}
	return field.Norm(r.cells[i])
}

// Raw returns the value exactly as excelize produced it, with no normalisation.
// Use it only when trailing whitespace is itself meaningful.
func (r Row) Raw(col string) string {
	i, ok := lookupIndex(r.index, col)
	if !ok || i >= len(r.cells) {
		return ""
	}
	return r.cells[i]
}

// At returns the value of a zero-based column position.
func (r Row) At(i int) string {
	if i < 0 || i >= len(r.cells) {
		return ""
	}
	return field.Norm(r.cells[i])
}

// Map returns the row as a map keyed by the verbatim header text. This is the
// generic shape source implementers hand to a payload struct; prefer the typed
// accessors when the column's type is known.
//
// The returned map is a fresh copy and is safe to retain after Next.
func (r Row) Map() map[string]string {
	m := make(map[string]string, len(r.header))
	for i, name := range r.header {
		if i < len(r.cells) {
			m[name] = field.Norm(r.cells[i])
		} else {
			m[name] = ""
		}
	}
	return m
}

// Clone returns a deep copy that stays valid after the iterator advances.
func (r Row) Clone() Row {
	cells := make([]string, len(r.cells))
	copy(cells, r.cells)
	r.cells = cells
	return r
}

// IsEmpty reports whether every cell in the row is blank.
func (r Row) IsEmpty() bool { return allBlank(r.cells) }

// Date parses a column as a date.
//
// A missing date returns the zero time.Time with a nil error, including the
// literal "1-1-1900" that ERCOT writes for "no date". Test the result with
// IsZero; testing for the year 1900 is the bug this exists to prevent.
func (r Row) Date(col string) (time.Time, error) {
	t, err := field.Date(r.Get(col))
	if err != nil {
		return time.Time{}, r.wrap(col, err)
	}
	return t, nil
}

// Float parses a column as a float64. Blank returns 0 with a nil error.
//
// Zero and negative results are returned unchanged and are real data: a
// negative capacity encodes the net change for a repowering project, where the
// new units are smaller than the ones they replace. Callers must not treat
// "<= 0" as missing.
func (r Row) Float(col string) (float64, error) {
	f, err := field.Float(r.Get(col))
	if err != nil {
		return 0, r.wrap(col, err)
	}
	return f, nil
}

// Int parses a column as an int64. Blank returns 0 with a nil error.
func (r Row) Int(col string) (int64, error) {
	i, err := field.Int(r.Get(col))
	if err != nil {
		return 0, r.wrap(col, err)
	}
	return i, nil
}

// Bool parses a column as a bool, accepting Yes/No, Y/N, True/False, 1/0 and a
// bare "X". Blank returns false with a nil error.
func (r Row) Bool(col string) (bool, error) {
	b, err := field.Bool(r.Get(col))
	if err != nil {
		return false, r.wrap(col, err)
	}
	return b, nil
}

// wrap adds the sheet, row and column to a conversion error so a warning line
// identifies the exact cell.
func (r Row) wrap(col string, err error) error {
	return fmt.Errorf("xlsx: %s!%s row %d: %w", r.sheet, col, r.num, err)
}
