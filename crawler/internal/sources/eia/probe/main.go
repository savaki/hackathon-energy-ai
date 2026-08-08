//go:build probe

// Command probe inspects and trims a live EIA-860M workbook. It is excluded
// from normal builds by the `probe` build tag and exists so the testdata
// fixture can be regenerated from a fresh release rather than hand-edited.
//
//	# describe a workbook: sheets, header layout, ERCO count, status values
//	go run -tags probe ./internal/sources/eia/probe june_generator2026.xlsx
//
//	# regenerate the fixture: real rows, real header layout, ~12 KB
//	go run -tags probe ./internal/sources/eia/probe \
//	    june_generator2026.xlsx internal/sources/eia/testdata/eia860m-june2026-sample.xlsx
package main

import (
	"fmt"
	"os"

	"github.com/xuri/excelize/v2"
)

// fixtureSheets are the sheets the fixture keeps. Planned is the one that
// matters; Operating exercises the off-ladder availability codes and
// Planned_PR proves Puerto Rico is not mistaken for the national sheet.
var fixtureSheets = []string{"Planned", "Operating", "Planned_PR"}

// headerRow is the 1-based row the real workbooks put their column names on.
// The production parser finds it by marker scan; the trimmer only needs to
// preserve the layout, not discover it.
const headerRow = 3

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: probe <workbook.xlsx> [trimmed-output.xlsx]")
		os.Exit(2)
	}
	var err error
	if len(os.Args) > 2 {
		err = trim(os.Args[1], os.Args[2])
	} else {
		err = describe(os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// describe prints the structure of every sheet, plus the ERCO row count and
// the distinct Status values on the Planned sheet.
func describe(path string) error {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only

	fmt.Println("SHEETS:", f.GetSheetList())
	for _, sheet := range f.GetSheetList() {
		rows, err := f.GetRows(sheet)
		if err != nil {
			fmt.Printf("%s: ERROR %v\n", sheet, err)
			continue
		}
		fmt.Printf("\n=== %s: %d rows\n", sheet, len(rows))
		for i := 0; i < 5 && i < len(rows); i++ {
			fmt.Printf("  row%d (%d cells): %q\n", i+1, len(rows[i]), rows[i])
		}
		if len(rows) <= headerRow {
			continue
		}
		hdr := rows[headerRow-1]
		erco, statuses := 0, map[string]int{}
		for _, r := range rows[headerRow:] {
			if cell(hdr, r, "Balancing Authority Code") == "ERCO" {
				erco++
			}
			if s := cell(hdr, r, "Status"); s != "" {
				statuses[s]++
			}
		}
		fmt.Printf("  ERCO rows: %d\n", erco)
		if len(statuses) > 0 {
			fmt.Println("  STATUS VALUES:")
			for s, n := range statuses {
				fmt.Printf("    %4d  %q\n", n, s)
			}
		}
	}
	return nil
}

// trim writes a small workbook preserving the real sheet names, title row,
// blank second row and header row, plus a sample of real data rows chosen to
// cover every distinct status code and a handful of ERCO projects.
func trim(src, dst string) error {
	in, err := excelize.OpenFile(src)
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck // read-only

	out := excelize.NewFile()
	defer out.Close() //nolint:errcheck // written via SaveAs

	for i, sheet := range fixtureSheets {
		rows, err := in.GetRows(sheet)
		if err != nil {
			return fmt.Errorf("reading %s: %w", sheet, err)
		}
		if len(rows) <= headerRow {
			return fmt.Errorf("sheet %s has only %d rows", sheet, len(rows))
		}
		if i == 0 {
			out.SetSheetName("Sheet1", sheet)
		} else if _, err := out.NewSheet(sheet); err != nil {
			return err
		}

		write := func(rowIdx int, values []string) error {
			cells := make([]any, len(values))
			for j, v := range values {
				cells[j] = v
			}
			ref, err := excelize.CoordinatesToCellName(1, rowIdx+1)
			if err != nil {
				return err
			}
			return out.SetSheetRow(sheet, ref, &cells)
		}
		// Row 1 is the title, row 2 is deliberately left blank, row 3 the header.
		if err := write(0, rows[0]); err != nil {
			return err
		}
		if err := write(headerRow-1, rows[headerRow-1]); err != nil {
			return err
		}

		hdr := rows[headerRow-1]
		seenStatus := map[string]bool{}
		ercoKept, next := 0, headerRow
		for _, r := range rows[headerRow:] {
			status := cell(hdr, r, "Status")
			isERCO := cell(hdr, r, "Balancing Authority Code") == "ERCO"
			if seenStatus[status] && !(isERCO && ercoKept < 8) {
				continue
			}
			seenStatus[status] = true
			if isERCO {
				ercoKept++
			}
			if err := write(next, r); err != nil {
				return err
			}
			next++
			if next > 30 {
				break
			}
		}
		fmt.Printf("%s: wrote %d rows (%d ERCO, %d distinct statuses)\n",
			sheet, next-headerRow, ercoKept, len(seenStatus))
	}
	return out.SaveAs(dst)
}

// cell reads a named column from a row, tolerating a short row.
func cell(header, row []string, name string) string {
	for i, h := range header {
		if h == name && i < len(row) {
			return row[i]
		}
	}
	return ""
}
