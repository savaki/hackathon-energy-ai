package sec_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/sources/sec"
)

func TestSearchQueryURL(t *testing.T) {
	t.Parallel()
	q := sec.SearchQuery{
		Phrase: "interconnection agreement",
		Forms:  []string{"8-K"},
	}
	got := q.URL(sec.DefaultFTSBase)
	want := "https://efts.sec.gov/LATEST/search-index?forms=8-K&q=%22interconnection+agreement%22"
	if got != want {
		t.Errorf("URL:\n got %s\nwant %s", got, want)
	}
}

func TestSearchQueryURL_windowAndPaging(t *testing.T) {
	t.Parallel()
	q := sec.SearchQuery{
		Phrase: "data center campus",
		Forms:  []string{"8-K", "10-K", "10-Q"},
		Since:  time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		Until:  time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC),
		From:   200,
	}
	got := q.URL(sec.DefaultFTSBase)
	for _, want := range []string{
		"q=%22data+center+campus%22",
		"forms=8-K%2C10-K%2C10-Q",
		"dateRange=custom",
		"startdt=2025-01-01",
		"enddt=2025-12-31",
		"from=200",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("URL %s missing %s", got, want)
		}
	}
}

func TestSearchQueryURL_deterministicAndPreQuoted(t *testing.T) {
	t.Parallel()
	a := sec.SearchQuery{Phrase: "combined-cycle"}.URL(sec.DefaultFTSBase)
	b := sec.SearchQuery{Phrase: "combined-cycle"}.URL(sec.DefaultFTSBase)
	if a != b {
		t.Errorf("URL not deterministic: %s != %s", a, b)
	}
	quoted := sec.SearchQuery{Phrase: `"combined-cycle"`}.URL(sec.DefaultFTSBase)
	if quoted != a {
		t.Errorf("pre-quoted phrase should render identically:\n got %s\nwant %s", quoted, a)
	}
	// From=0 must not emit from=, so page zero's URL matches a query that
	// never mentions paging — that is the conditional-request key.
	if strings.Contains(a, "from=") {
		t.Errorf("page zero must not carry from=: %s", a)
	}
}

func TestDecodeResponse_fixture(t *testing.T) {
	t.Parallel()
	r, err := sec.DecodeResponse(readFixture(t, "fts_interconnection.json"))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	if r.Hits.Total.Value != 3 || r.Hits.Total.Relation != "eq" {
		t.Errorf("total = %+v, want 3/eq", r.Hits.Total)
	}
	if len(r.Hits.Hits) != 3 {
		t.Fatalf("hits = %d, want 3", len(r.Hits.Hits))
	}
	h := r.Hits.Hits[0]
	if h.ID != "0000950172-05-002035:was5260ex10-1.txt" {
		t.Errorf("hit id = %q", h.ID)
	}
	src := h.Source
	if src.Accession != "0000950172-05-002035" {
		t.Errorf("adsh = %q", src.Accession)
	}
	if len(src.CIKs) != 1 || src.CIKs[0] != "0000767404" {
		t.Errorf("ciks = %v", src.CIKs)
	}
	if src.FileDate != "2005-06-29" {
		t.Errorf("file_date = %q", src.FileDate)
	}
	if len(src.RootForms) != 1 || src.RootForms[0] != "8-K" {
		t.Errorf("root_forms = %v", src.RootForms)
	}
	if len(src.BizStates) != 1 || src.BizStates[0] != "TX" {
		t.Errorf("biz_states = %v", src.BizStates)
	}
	if src.FileType != "EX-10.1" {
		t.Errorf("file_type = %q", src.FileType)
	}
}

func TestDecodeResponse_serviceError(t *testing.T) {
	t.Parallel()
	// The exact shape efts.sec.gov answers for from=10000 (verified
	// 2026-08-08), trimmed.
	body := `{"errorType":"ResponseError","errorMessage":"search_phase_execution_exception: Result window is too large"}`
	_, err := sec.DecodeResponse([]byte(body))
	if err == nil {
		t.Fatal("DecodeResponse accepted a service error body")
	}
	if !strings.Contains(err.Error(), "Result window is too large") {
		t.Errorf("error should carry the service message, got %v", err)
	}
}

func TestParseDisplayName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in                 string
		name, cik, tickers string
	}{
		{"ZOND PANAERO WINDSYSTEM PARTNERS I  (CIK 0000767404)", "ZOND PANAERO WINDSYSTEM PARTNERS I", "0000767404", ""},
		{"CONSOLIDATED EDISON INC  (ED)  (CIK 0001047862)", "CONSOLIDATED EDISON INC", "0001047862", "ED"},
		{"Tri-State Generation & Transmission Association, Inc.  (CIK 0001637880)", "Tri-State Generation & Transmission Association, Inc.", "0001637880", ""},
		// A format drift must degrade to a name, never drop the record.
		{"Some Company LLC", "Some Company LLC", "", ""},
	}
	for _, c := range cases {
		name, cik, ticker := sec.ParseDisplayName(c.in)
		if name != c.name || cik != c.cik || ticker != c.tickers {
			t.Errorf("ParseDisplayName(%q) = (%q, %q, %q), want (%q, %q, %q)",
				c.in, name, cik, ticker, c.name, c.cik, c.tickers)
		}
	}
}

func TestSplitHitID(t *testing.T) {
	t.Parallel()
	acc, doc, err := sec.SplitHitID("0000950172-05-002035:was5260ex10-1.txt")
	if err != nil {
		t.Fatalf("SplitHitID: %v", err)
	}
	if acc != "0000950172-05-002035" || doc != "was5260ex10-1.txt" {
		t.Errorf("SplitHitID = (%q, %q)", acc, doc)
	}
	for _, bad := range []string{"", "no-colon", ":doc", "acc:"} {
		if _, _, err := sec.SplitHitID(bad); err == nil {
			t.Errorf("SplitHitID(%q) accepted a malformed id", bad)
		}
	}
}

func TestArchiveURL(t *testing.T) {
	t.Parallel()
	// Verified live 2026-08-08: this exact URL answers 200.
	got, err := sec.ArchiveURL(sec.DefaultArchiveBase, "0000767404", "0000950172-05-002035", "was5260ex10-1.txt")
	if err != nil {
		t.Fatalf("ArchiveURL: %v", err)
	}
	want := "https://www.sec.gov/Archives/edgar/data/767404/000095017205002035/was5260ex10-1.txt"
	if got != want {
		t.Errorf("ArchiveURL:\n got %s\nwant %s", got, want)
	}
}

func TestArchiveURL_rejectsUnsafeInput(t *testing.T) {
	t.Parallel()
	cases := []struct{ cik, acc, doc string }{
		{"", "0000950172-05-002035", "a.txt"},
		{"not-a-cik", "0000950172-05-002035", "a.txt"},
		{"0000767404", "", "a.txt"},
		{"0000767404", "0000950172-05-002035", ""},
		{"0000767404", "0000950172-05-002035", "../secret"},
		{"0000767404", "0000950172-05-002035", "a/b.txt"},
		{"0000767404", "0000950172-05-002035", "a.txt?x=1"},
	}
	for _, c := range cases {
		if u, err := sec.ArchiveURL(sec.DefaultArchiveBase, c.cik, c.acc, c.doc); err == nil {
			t.Errorf("ArchiveURL(%q, %q, %q) = %q, want error", c.cik, c.acc, c.doc, u)
		}
	}
}

func TestCompanies_positionalFallback(t *testing.T) {
	t.Parallel()
	src := sec.HitSource{
		CIKs:         []string{"0001234567"},
		DisplayNames: []string{"Mystery Filer Without Suffix"},
	}
	got := sec.Companies(src)
	if len(got) != 1 {
		t.Fatalf("Companies = %d entries", len(got))
	}
	if got[0].CIK != "0001234567" || got[0].Name != "Mystery Filer Without Suffix" {
		t.Errorf("Companies fallback = %+v", got[0])
	}
}

func TestTotalTruncated(t *testing.T) {
	t.Parallel()
	if (sec.Total{Value: 792, Relation: "eq"}).Truncated() {
		t.Error("an exact count under the cap is not truncated")
	}
	// Verified 2026-08-08: an over-cap query reports {10000, gte}.
	if !(sec.Total{Value: 10000, Relation: "gte"}).Truncated() {
		t.Error("relation gte means truncated")
	}
}

// TestFlexInt_bothLiveShapes pins the 2026-08-08 production failure: the live
// index serves _source.sequence as a bare number on some hits and a quoted
// string on others, and the first networked run failed on the string form.
func TestFlexInt_bothLiveShapes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in      string
		want    sec.FlexInt
		wantErr bool
	}{
		{in: `2`, want: 2},
		{in: `"2"`, want: 2},
		{in: `null`, want: 0},
		{in: `""`, want: 0},
		{in: `"ex-10"`, wantErr: true},
	}
	for _, tc := range cases {
		var got sec.FlexInt
		err := got.UnmarshalJSON([]byte(tc.in))
		if tc.wantErr != (err != nil) {
			t.Errorf("UnmarshalJSON(%s) error = %v, wantErr %v", tc.in, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("UnmarshalJSON(%s) = %d, want %d", tc.in, got, tc.want)
		}
	}

	var hs sec.HitSource
	if err := json.Unmarshal([]byte(`{"sequence":"7","file_date":"2026-08-01"}`), &hs); err != nil {
		t.Fatalf("HitSource with string sequence: %v", err)
	}
	if hs.Sequence != 7 {
		t.Errorf("Sequence = %d, want 7", hs.Sequence)
	}
}
