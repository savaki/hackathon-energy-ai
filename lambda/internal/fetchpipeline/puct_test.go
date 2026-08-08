package fetchpipeline

import (
	"strings"
	"testing"
)

func TestParseDailyFilings(t *testing.T) {
	html := `<!doctype html><html><body>
<table><tr><td>not it</td></tr></table>
<table>
  <tr><th>Control Number</th><th>Item Number</th><th>Item Type</th><th>Date Filed</th><th>Utility Type</th><th>Filing Party</th><th>Filing Description</th></tr>
  <tr><td><b>57481</b></td><td>2</td><td>PRJ</td><td>8/8/2026</td><td>E</td><td>Example Energy LLC</td><td>Standard Generation <span>Interconnection Agreement</span></td></tr>
  <tr><td colspan="7">1 2 3 Next</td></tr>
</table></body></html>`
	got, err := ParseDailyFilings([]byte(html), "https://interchange.puc.texas.gov/search/dailyfilings/?x=1")
	if err != nil {
		t.Fatalf("ParseDailyFilings: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d filings, want 1", len(got))
	}
	if got[0].ControlNumber != "57481" || got[0].ItemNumber != "2" {
		t.Fatalf("identity = %#v", got[0])
	}
	if !strings.Contains(got[0].FilingDescription, "Interconnection Agreement") {
		t.Fatalf("description = %q", got[0].FilingDescription)
	}
	wantURL := "https://interchange.puc.texas.gov/search/documents/?controlNumber=57481&itemNumber=2"
	if got[0].DocumentsURL != wantURL {
		t.Fatalf("documents_url = %q, want %q", got[0].DocumentsURL, wantURL)
	}
}

func TestParseDailyFilingsRejectsSearchForm(t *testing.T) {
	_, err := ParseDailyFilings([]byte("<html><table><tr><th>Search</th></tr></table></html>"), "https://example.test")
	if err == nil {
		t.Fatal("expected missing results table error")
	}
}
