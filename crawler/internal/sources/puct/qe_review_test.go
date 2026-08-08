package puct_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/puct"
)

// TestParseSGIA_unnumberedAmendmentForms is a regression test for amendment
// spellings that carry no ordinal.
//
// "AMENDMENT TO THE INTERCONNECTION AGREEMENT" appears in docket 35077 and has
// neither an "AMENDMENT NO. n", an ordinal word, nor any word before
// "AMENDMENT" for an ordinal pattern to anchor on. It was previously read as an
// original agreement, which would overstate the number of new interconnections
// — the single most load-bearing number this source produces.
func TestParseSGIA_unnumberedAmendmentForms(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		description string
		wantForm    string
		wantNumber  int
	}{
		{
			name:        "bare amendment to, no ordinal anywhere",
			description: "AMENDMENT TO THE INTERCONNECTION AGREEMENT",
			wantForm:    "amendment_unnumbered",
			wantNumber:  0,
		},
		{
			name: "bare amendment to, with both parties named",
			description: "AMENDMENT TO THE INTERCONNECTION AGREEMENT BETWEEN " +
				"ONCOR ELECTRIC DELIVERY COMPANY LLC AND FOO SOLAR LLC",
			wantForm:   "amendment_unnumbered",
			wantNumber: 0,
		},
		{
			name: "amended and restated with no ordinal is the first restatement",
			description: "AMENDED AND RESTATED ERCOT STANDARD GENERATION INTERCONNECTION " +
				"AGREEMENT BETWEEN AEP TEXAS INC. AND BAR WIND LLC",
			wantForm:   "amended_and_restated",
			wantNumber: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a, ok := puct.ParseSGIA(tt.description, "ONCOR ELECTRIC DELIVERY COMPANY LLC")
			if !ok {
				t.Fatalf("ParseSGIA(%q) reported not-an-agreement", tt.description)
			}
			if !a.IsAmendment {
				t.Errorf("IsAmendment = false, want true")
			}
			if a.AmendmentForm != tt.wantForm {
				t.Errorf("AmendmentForm = %q, want %q", a.AmendmentForm, tt.wantForm)
			}
			if a.AmendmentNumber != tt.wantNumber {
				t.Errorf("AmendmentNumber = %d, want %d", a.AmendmentNumber, tt.wantNumber)
			}
		})
	}
}

// TestParseSGIA_originalAgreementIsNotMarkedAsAnAmendment guards the other
// direction: the unnumbered-amendment rule above must not start reporting
// ordinary new agreements as amendments.
func TestParseSGIA_originalAgreementIsNotMarkedAsAnAmendment(t *testing.T) {
	t.Parallel()
	for _, d := range []string{
		"ERCOT STANDARD GENERATION INTERCONNECTION AGREEMENT BETWEEN AEP TEXAS INC. AND BT CANTWELL SOLAR, LLC (Arroyo Storage)",
		"Interconnection agreement between Oncor Electric Delivery Company LLC and Nextera Energy Resources Interconnection Holdings, LLC (Trojan Solar)",
		"GENERATION INTERCONNECTION AGREEMENT WITH ROUTE 66 WIND POWER LLC",
	} {
		a, ok := puct.ParseSGIA(d, "AEP TEXAS INC.")
		if !ok {
			t.Errorf("ParseSGIA(%q) reported not-an-agreement", d)
			continue
		}
		if a.IsAmendment {
			t.Errorf("ParseSGIA(%q): IsAmendment = true, want false (form=%q)", d, a.AmendmentForm)
		}
	}
}

// TestParseDaily_headersMatchButValuesMovedIsNotAnEmptySuccess covers the
// failure mode that sits between "wrong page" and "healthy page": the results
// table is present and its column labels are exactly right, but the control and
// item numbers are no longer in the columns that carry those labels.
//
// Header matching alone cannot see that. Without the guard, every row fails its
// natural-key check, the parse returns zero filings and a nil error, and the run
// reports success — which for a daily change feed is indistinguishable from a
// quiet day and would go unnoticed for as long as it took someone to ask why
// nothing had been filed in a month.
func TestParseDaily_headersMatchButValuesMovedIsNotAnEmptySuccess(t *testing.T) {
	t.Parallel()

	row := "<tr><td></td><td></td><td>PRJ</td><td>08/05/2026</td>" +
		"<td>ELECTRIC</td><td>SOME UTILITY</td><td>Some filing</td></tr>"
	page := `<html><body><table>` +
		`<tr><th>Control Number</th><th>Item Number</th><th>Item Type</th>` +
		`<th>Date Filed</th><th>Utility Type</th><th>Filing Party</th>` +
		`<th>Filing Description</th></tr>` +
		strings.Repeat(row, 5) +
		`</table></body></html>`

	c := puct.NewDailyFilings(puct.DailyConfig{})
	got, err := c.ParseDaily([]byte(page), "https://interchange.puc.texas.gov/search/dailyfilings/?x=1")
	if !errors.Is(err, puct.ErrAllRowsDropped) {
		t.Fatalf("ParseDaily returned (%d filings, err=%v); want an error wrapping ErrAllRowsDropped",
			len(got), err)
	}

	var typed *puct.AllRowsDroppedError
	if !errors.As(err, &typed) {
		t.Fatalf("error is not an *AllRowsDroppedError: %v", err)
	}
	if typed.Rows != 5 {
		t.Errorf("Rows = %d, want 5", typed.Rows)
	}
	if !strings.Contains(typed.Error(), "dailyfilings") {
		t.Errorf("error does not name the page: %s", typed)
	}
}

// TestParseDaily_quietDayIsStillAnEmptySuccess is the other side of the guard:
// a page with no filings must not be reported as drift.
func TestParseDaily_quietDayIsStillAnEmptySuccess(t *testing.T) {
	t.Parallel()
	page := `<html><body><table>` +
		`<tr><th>Control Number</th><th>Item Number</th><th>Item Type</th>` +
		`<th>Date Filed</th><th>Utility Type</th><th>Filing Party</th>` +
		`<th>Filing Description</th></tr>` +
		`<tr><td colspan="7">&laquo;&laquo; &laquo; 1 &raquo; &raquo;&raquo;</td></tr>` +
		`</table></body></html>`

	c := puct.NewDailyFilings(puct.DailyConfig{})
	got, err := c.ParseDaily([]byte(page), "https://interchange.puc.texas.gov/search/dailyfilings/?x=1")
	if err != nil {
		t.Fatalf("ParseDaily on a quiet day: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("got %d filings, want 0", len(got))
	}
}

// TestParseDocket_pagerRowIsNotAFiling is a regression test for a junk record.
//
// The Interchange renders its pager as a colspan cell inside the results table.
// htmltable correctly expands it across every column, which gives the row a
// non-empty item number and lets it pass a naive natural-key check. Parsing the
// real 2,000-row page for docket 35077 produced 2,001 filings before this was
// fixed — the extra one being a record whose item number, file stamp, party and
// description were all "«« « 1 2 » »» Export to Excel".
//
// It would have been emitted once per docket page on every run, and it looks
// enough like a record to survive a casual eyeball of the output.
func TestParseDocket_pagerRowIsNotAFiling(t *testing.T) {
	t.Parallel()

	page := `<html><body><table>` +
		`<tr><th>Item</th><th>File Stamp</th><th>Party</th>` +
		`<th>Item Type</th><th>Filing Description</th></tr>` +
		`<tr><td>1</td><td>11/29/2007</td><td>PUC ELECTRIC INDUSTRY OVERSIGHT</td>` +
		`<td>PRJ</td><td>ERCOT STANDARD GENERATION INTERCONNECTION AGREEMENT ` +
		`BETWEEN AEP TEXAS INC. AND BT CANTWELL SOLAR, LLC</td></tr>` +
		`<tr><td>2</td><td>11/30/2007</td><td>ONCOR ELECTRIC DELIVERY COMPANY LLC</td>` +
		`<td>PRJ</td><td>Interconnection agreement between Oncor Electric Delivery ` +
		`Company LLC and Stillhouse Solar LLC</td></tr>` +
		`<tr><td colspan="5">&laquo;&laquo; &laquo; 1 2 &raquo; &raquo;&raquo; Export to Excel</td></tr>` +
		`</table></body></html>`

	c := puct.NewDocket(puct.DocketConfig{})
	got, err := c.ParseDocket([]byte(page), "https://example.invalid", "35077")
	if err != nil {
		t.Fatalf("ParseDocket: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d filings, want 2 (the pager row must not be one)", len(got))
	}
	for _, f := range got {
		if strings.Contains(f.ItemNumber, "»") || strings.Contains(f.FilingDescription, "Export to Excel") {
			t.Errorf("pager row leaked into records: %+v", f)
		}
		if f.ItemNumber != "1" && f.ItemNumber != "2" {
			t.Errorf("unexpected item number %q", f.ItemNumber)
		}
	}
}
