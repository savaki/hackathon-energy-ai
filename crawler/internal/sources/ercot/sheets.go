package ercot

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/xlsx"
)

// headerMarker is the cell every project sheet's header row contains. Header
// rows are found by scanning for it, never by row number: the header sits on
// row 31 of Large Gen, row 15 of Small Gen, row 8 of the update sheets and row
// 22 of the pre-2019 layout, and ERCOT moves them when it edits the notes block
// above the table.
const headerMarker = "INR"

// maxHeaderStack bounds how many rows a stacked header may span. The observed
// maximum is 5 (Large Gen, rows 31-35); the bound stops a sheet with a blank
// INR column from consuming the whole file as header.
const maxHeaderStack = 12

// sheetAliases lists the names one logical table has had. ERCOT restructured
// the workbook between the 2018 layout and the current one: a single "Project
// Details" sheet became "Project Details - Large Gen" plus a separate small-gen
// sheet, and the update sheets lost their "Project " prefix.
//
// Order matters only in that the first existing name wins; the names are
// mutually exclusive in every observed edition.
var (
	largeGenSheets     = []string{"Project Details - Large Gen", "Project Details"}
	smallGenSheets     = []string{"Project Details - Small Gen"}
	inactiveSheets     = []string{"Inactive Projects", "Project Inactive Update"}
	cancellationSheets = []string{"Cancellation Update", "Project Cancellation Update"}
	commissioningSheet = []string{"Commissioning Update", "Project Commissioning Update"}
)

// ErrSheetMissing reports that none of a table's known sheet names exist in a
// workbook. It is not fatal for the optional sheets: a 2018 edition has no
// small-gen sheet at all.
var ErrSheetMissing = errors.New("ercot: no known sheet name present")

// resolveSheet returns the first alias present in the workbook.
func resolveSheet(wb *xlsx.Workbook, aliases []string) (string, error) {
	for _, name := range aliases {
		if s, ok := wb.FindSheet(name); ok {
			return s, nil
		}
	}
	return "", fmt.Errorf("%w: tried %s (have: %s)",
		ErrSheetMissing, strings.Join(aliases, ", "), strings.Join(wb.Sheets(), ", "))
}

// table is a resolved sheet: its name, its header row, the composed column
// names and the first data row.
type table struct {
	Sheet     string
	HeaderRow int
	DataRow   int
	// Columns are the composed header names, indexed by zero-based column.
	Columns []string
	// index maps a normalised column name to its position.
	index map[string]int
}

// placeholderRE matches the positional names internal/parse/xlsx gives blank
// header cells ("Column L", "Column 3"). They are not real column names and
// must not become part of a composed header.
var placeholderRE = regexp.MustCompile(`^Column (?:[A-Z]{1,3}|\d+)$`)

// dedupeSuffixRE matches the " (2)" suffix internal/parse/xlsx appends to
// duplicate names within one header row. Two columns of a stacked header
// legitimately carry the same fragment ("Requirements for", "Models"), so the
// suffix must be stripped before the fragments are joined or the composed name
// would not match the published column name.
//
// The leading whitespace is required, not optional. ERCOT's own header
// fragment "Guide Section 6.9(1)" ends in a parenthesised digit with no space
// before it, and stripping that turns the Section 6.9(1) column into the
// Section 6.9 column — two different Planning Guide requirements.
var dedupeSuffixRE = regexp.MustCompile(`\s+\(\d+\)$`)

// openTable resolves a sheet and composes its stacked header.
//
// # Why the header needs composing
//
// docs/SOURCES.md lists "Change indicators: Proj Name, MW Size, COD, SFS/NtP,
// FIS Request, Status Change INA-to-PLN" as a Large Gen column. No cell
// contains that string. The header is stacked across rows 31-35 with one
// fragment per row and no merge holding them together, so reading row 31 alone
// yields a blank cell for that column — six of the thirty-one Large Gen columns
// are lost that way, including every permit-adjacent one.
//
// Columns that ARE merged down the stack (A31:A35 "INR") repeat their value on
// every row of the merge once internal/parse/xlsx resolves them, so a fragment
// identical to the one before it is dropped rather than repeated.
func openTable(wb *xlsx.Workbook, aliases []string) (table, error) {
	sheet, err := resolveSheet(wb, aliases)
	if err != nil {
		return table{}, err
	}
	headerRow, err := wb.FindHeaderRow(sheet, headerMarker)
	if err != nil {
		return table{}, fmt.Errorf("ercot: sheet %q: %w", sheet, err)
	}
	base, err := wb.Header(sheet, headerRow)
	if err != nil {
		return table{}, fmt.Errorf("ercot: sheet %q header row %d: %w", sheet, headerRow, err)
	}
	inrCol := -1
	for i, name := range base {
		if field.Key(name) == field.Key(headerMarker) {
			inrCol = i
			break
		}
	}
	if inrCol < 0 {
		return table{}, fmt.Errorf("ercot: sheet %q: marker %q found by scan but absent from the resolved header %v",
			sheet, headerMarker, base)
	}

	fragments := make([][]string, len(base))
	appendFragment := func(col int, v string) {
		if col >= len(fragments) {
			return
		}
		v = strings.TrimSpace(dedupeSuffixRE.ReplaceAllString(v, ""))
		if v == "" || placeholderRE.MatchString(v) {
			return
		}
		if n := len(fragments[col]); n > 0 && fragments[col][n-1] == v {
			return // a merged cell repeated down the stack
		}
		fragments[col] = append(fragments[col], v)
	}
	for i, name := range base {
		appendFragment(i, name)
	}

	// Walk the rows below the header until the INR column holds a value: that
	// row is the first data row, and everything above it is header.
	dataRow := 0
	for r := headerRow + 1; r < headerRow+1+maxHeaderStack; r++ {
		vals, err := wb.Header(sheet, r)
		if err != nil {
			break
		}
		if inrCol < len(vals) {
			v := strings.TrimSpace(dedupeSuffixRE.ReplaceAllString(vals[inrCol], ""))
			// The INR column is merged down the stack on Large Gen, so it reads
			// back as the literal "INR" on every header row. A value that is
			// neither the marker nor a placeholder is data.
			if v != "" && !placeholderRE.MatchString(v) && field.Key(v) != field.Key(headerMarker) {
				dataRow = r
				break
			}
		}
		for i, name := range vals {
			appendFragment(i, name)
		}
	}
	if dataRow == 0 {
		// A sheet with a header and no rows is legitimate (an edition with no
		// cancellations). Treat the row after the stack as the data row.
		dataRow = headerRow + 1
	}

	columns := make([]string, len(fragments))
	for i, parts := range fragments {
		columns[i] = strings.Join(parts, " ")
	}
	return table{
		Sheet:     sheet,
		HeaderRow: headerRow,
		DataRow:   dataRow,
		Columns:   columns,
		index:     buildIndex(columns),
	}, nil
}

// buildIndex maps normalised column names to positions. Both the composed name
// and its normalised key are registered so lookups can be lenient about case
// and whitespace, which is how the same code reads "GIM Study Phase" and the
// 2018 layout's "GINR Study Phase".
func buildIndex(columns []string) map[string]int {
	idx := make(map[string]int, len(columns)*2)
	for i, name := range columns {
		if name == "" {
			continue
		}
		if _, dup := idx[name]; !dup {
			idx[name] = i
		}
		if k := field.Key(name); k != name {
			if _, dup := idx[k]; !dup {
				idx[k] = i
			}
		}
	}
	return idx
}

// Col returns the zero-based position of the first alias present in the table.
//
// Aliases exist because ERCOT renames columns between layouts without changing
// their meaning: "GIM Study Phase" was "GINR Study Phase" before the RIOO
// migration, and "Meets All Planning Guide Section 6.9 Requirements..." was
// "Meets Planning Guide Section 6.9 Requirements...".
func (t table) Col(aliases ...string) (int, bool) {
	for _, a := range aliases {
		if i, ok := t.index[a]; ok {
			return i, true
		}
		if i, ok := t.index[field.Key(a)]; ok {
			return i, true
		}
	}
	// Fall back to a prefix match. The long Planning Guide headers are
	// assembled from five fragments and a single extra space in the source
	// would otherwise lose the column entirely.
	for _, a := range aliases {
		want := field.Key(a)
		if len(want) < 12 {
			continue // too short to match safely
		}
		for i, name := range t.Columns {
			if k := field.Key(name); strings.HasPrefix(k, want) || (strings.HasPrefix(want, k) && len(k) >= 12) {
				return i, true
			}
		}
	}
	return -1, false
}

// MustCol is Col with a typed error naming the columns that were actually
// found, so a schema drift is a legible failure rather than an empty result.
func (t table) MustCol(aliases ...string) (int, error) {
	if i, ok := t.Col(aliases...); ok {
		return i, nil
	}
	return -1, fmt.Errorf("ercot: sheet %q has none of the columns %s (header row %d has: %s)",
		t.Sheet, strings.Join(aliases, " | "), t.HeaderRow, strings.Join(nonEmpty(t.Columns), ", "))
}

func nonEmpty(ss []string) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// rows returns an iterator over the table's data rows.
//
// The iterator's own header is the sheet's raw header row, which is not the
// composed one, so callers read cells positionally through the indices Col
// returns rather than by name.
func (t table) rows(wb *xlsx.Workbook) (*xlsx.RowIter, error) {
	return wb.Rows(t.Sheet,
		xlsx.WithHeaderRow(t.HeaderRow),
		xlsx.WithDataStartRow(t.DataRow),
		xlsx.SkipEmptyRows(true),
	)
}
