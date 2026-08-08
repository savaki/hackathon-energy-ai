package ercot

import (
	"errors"
	"testing"
	"time"
)

// TestDecodeEditions_RealArchiveShape exercises the actual response envelope,
// which is NOT the bare array docs/SOURCES.md's field list implies: it is
// {"ListDocsByRptTypeRes":{"DocumentList":[{"Document":{...}}]}}.
func TestDecodeEditions_RealArchiveShape(t *testing.T) {
	t.Parallel()
	eds, err := DecodeEditions(readFixture(t, fixtureDocList))
	if err != nil {
		t.Fatalf("DecodeEditions: %v", err)
	}
	if len(eds) == 0 {
		t.Fatal("no editions decoded from a live archive capture")
	}

	// reportTypeId=15933 mixes two report families. The live archive holds 98
	// GIS_Report_* editions and 69 Co-located_Battery_Identification_Report_*
	// editions, which have a different schema entirely.
	for _, e := range eds {
		if _, _, ok := parseFriendlyName(e.FriendlyName); !ok {
			t.Errorf("non-GIS edition survived the filter: %q", e.FriendlyName)
		}
		if e.Period.IsZero() {
			t.Errorf("edition %q has no period", e.FriendlyName)
		}
		if e.DocID == "" {
			t.Errorf("edition %q has no DocID", e.FriendlyName)
		}
		if e.PublishDate.IsZero() {
			t.Errorf("edition %q has no publish date", e.FriendlyName)
		}
	}

	// The fixture deliberately contains two co-located battery reports.
	for _, e := range eds {
		if containsFold(e.FriendlyName, "Battery") {
			t.Errorf("a Co-located Battery Identification Report was not filtered out: %q", e.FriendlyName)
		}
	}

	// Sorted oldest first.
	for i := 1; i < len(eds); i++ {
		if eds[i].Period.Before(eds[i-1].Period) {
			t.Errorf("editions are not sorted: %s came before %s", eds[i-1].Period, eds[i].Period)
		}
	}
}

// TestDecodeEditions_BulkPublishedLegacyEditionsOrderByPeriod is the ordering
// finding that the diff engine depends on.
//
// Every edition older than mid-2020 was uploaded in one backfill and carries
// the identical PublishDate 2020-06-29T15:45:17-05:00. Ordering by PublishDate
// would place December 2018, January 2019, July 2019 and April 2020 at the same
// instant, in arbitrary order, and diff them in that order.
func TestDecodeEditions_BulkPublishedLegacyEditionsOrderByPeriod(t *testing.T) {
	t.Parallel()
	eds, err := DecodeEditions(readFixture(t, fixtureDocList))
	if err != nil {
		t.Fatalf("DecodeEditions: %v", err)
	}

	var bulk []Edition
	for _, e := range eds {
		if e.PublishDate.Format("2006-01-02") == "2020-06-29" {
			bulk = append(bulk, e)
		}
	}
	if len(bulk) < 3 {
		t.Fatalf("fixture should contain several bulk-published editions, got %d", len(bulk))
	}
	// They share a publish date...
	for i := 1; i < len(bulk); i++ {
		if !bulk[i].PublishDate.Equal(bulk[0].PublishDate) {
			t.Fatalf("expected identical publish dates, got %v and %v", bulk[0].PublishDate, bulk[i].PublishDate)
		}
	}
	// ...but are still ordered chronologically by report period.
	for i := 1; i < len(bulk); i++ {
		if !bulk[i-1].Period.Before(bulk[i].Period) {
			t.Errorf("bulk editions not ordered by period: %s then %s", bulk[i-1].Period, bulk[i].Period)
		}
	}
}

// TestParseFriendlyName covers every naming convention the live archive uses.
func TestParseFriendlyName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in      string
		wantOK  bool
		want    Period
		wantRev string
	}{
		{in: "GIS_Report_July2026", wantOK: true, want: Period{2026, time.July}},
		{in: "GIS_Report_Jun2026", wantOK: true, want: Period{2026, time.June}},
		{in: "GIS_Report_April_2020", wantOK: true, want: Period{2020, time.April}},
		{in: "GIS_Report_December_2018", wantOK: true, want: Period{2018, time.December}},
		{in: "GIS_Report_July_2020_CORRECTION", wantOK: true, want: Period{2020, time.July}, wantRev: "CORRECTION"},
		{in: "GIS_Report_July_2020_CORRECTION2", wantOK: true, want: Period{2020, time.July}, wantRev: "CORRECTION2"},
		{in: "GIS_Report_June_2023_Corrected", wantOK: true, want: Period{2023, time.June}, wantRev: "Corrected"},
		{in: "GIS_Report_April_2022_Corrected", wantOK: true, want: Period{2022, time.April}, wantRev: "Corrected"},
		{in: "GIS_Report_April_2020_revised", wantOK: true, want: Period{2020, time.April}, wantRev: "revised"},
		// The other report family sharing reportTypeId=15933.
		{in: "Co-located_Battery_Identification_Report_June_2026", wantOK: false},
		{in: "Co-Located_Battery_Identification_Report_December_2022", wantOK: false},
		{in: "", wantOK: false},
		{in: "GIS_Report", wantOK: false},
		{in: "Some_Other_Report_July2026", wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()
			got, rev, ok := parseFriendlyName(tc.in)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if got != tc.want {
				t.Errorf("period = %v, want %v", got, tc.want)
			}
			if rev != tc.wantRev {
				t.Errorf("revision = %q, want %q", rev, tc.wantRev)
			}
		})
	}
}

// TestCurrent_CorrectionsSupersede: several months were re-published as
// corrections. Diffing every publication would emit a spurious change burst for
// the correction and another undoing it.
func TestCurrent_CorrectionsSupersede(t *testing.T) {
	t.Parallel()
	eds, err := DecodeEditions(readFixture(t, fixtureDocList))
	if err != nil {
		t.Fatalf("DecodeEditions: %v", err)
	}
	cur := Current(eds)

	seen := map[Period]int{}
	for _, e := range cur {
		seen[e.Period]++
	}
	for p, n := range seen {
		if n != 1 {
			t.Errorf("period %s appears %d times after Current(), want 1", p, n)
		}
	}
	// July 2020 exists three times in the fixture: the original plus two
	// corrections. CORRECTION2 was published last and must win.
	for _, e := range cur {
		if e.Period == (Period{2020, time.July}) {
			if e.Revision != "CORRECTION2" {
				t.Errorf("July 2020 resolved to revision %q, want CORRECTION2 (the latest publication)", e.Revision)
			}
		}
	}
}

func TestDecodeEditions_EmptyArchiveIsAnError(t *testing.T) {
	t.Parallel()
	// A syntactically valid response with no GIS editions must not look like
	// success: it is indistinguishable from the source being switched off.
	_, err := DecodeEditions([]byte(`{"ListDocsByRptTypeRes":{"DocumentList":[]}}`))
	if !errors.Is(err, ErrNoEditions) {
		t.Errorf("err = %v, want ErrNoEditions", err)
	}
}

func TestDecodeEditions_MalformedJSON(t *testing.T) {
	t.Parallel()
	if _, err := DecodeEditions([]byte(`not json`)); err == nil {
		t.Error("expected an error for malformed JSON")
	}
	if _, err := DecodeEditions(nil); err == nil {
		t.Error("expected an error for a nil body")
	}
}

// TestDecodeEditions_SkipsUnusableEntries asserts one bad record does not cost
// the other 97 editions.
func TestDecodeEditions_SkipsUnusableEntries(t *testing.T) {
	t.Parallel()
	body := []byte(`{"ListDocsByRptTypeRes":{"DocumentList":[
	 {"Document":{"DocID":"1","FriendlyName":"GIS_Report_July2026","PublishDate":"2026-08-03T15:39:49-05:00","Extension":"xlsx","SecurityStatus":"P","ContentSize":"100"}},
	 {"Document":{"DocID":"2","FriendlyName":"GIS_Report_June2026","PublishDate":"not-a-date","Extension":"xlsx","SecurityStatus":"P"}},
	 {"Document":{"DocID":"3","FriendlyName":"GIS_Report_May2026","PublishDate":"2026-06-01T00:00:00-05:00","Extension":"pdf","SecurityStatus":"P"}},
	 {"Document":{"DocID":"4","FriendlyName":"GIS_Report_April2026","PublishDate":"2026-05-01T00:00:00-05:00","Extension":"xlsx","SecurityStatus":"R"}},
	 {"Document":{"DocID":"","FriendlyName":"GIS_Report_March2026","PublishDate":"2026-04-01T00:00:00-05:00","Extension":"xlsx","SecurityStatus":"P"}}
	]}}`)
	eds, err := DecodeEditions(body)
	if err != nil {
		t.Fatalf("DecodeEditions: %v", err)
	}
	if len(eds) != 1 || eds[0].DocID != "1" {
		t.Fatalf("got %d editions %+v, want only the well-formed July 2026 entry", len(eds), eds)
	}
	if eds[0].ContentSize != 100 {
		t.Errorf("ContentSize = %d, want 100 (it arrives as a JSON string)", eds[0].ContentSize)
	}
}

// TestPeriod covers the ordering key's arithmetic and round-tripping.
func TestPeriod(t *testing.T) {
	t.Parallel()
	a := Period{2026, time.July}
	b := Period{2026, time.August}
	c := Period{2025, time.December}

	if a.String() != "2026-07" {
		t.Errorf("String = %q, want 2026-07", a.String())
	}
	if !a.Before(b) || b.Before(a) {
		t.Error("July 2026 should precede August 2026")
	}
	if !c.Before(a) {
		t.Error("December 2025 should precede July 2026")
	}
	if a.Compare(a) != 0 {
		t.Error("a period should compare equal to itself")
	}
	if (Period{}).IsZero() != true {
		t.Error("the zero period should report IsZero")
	}
	got, err := ParsePeriod("2026-07")
	if err != nil || got != a {
		t.Errorf("ParsePeriod round trip = %v, %v", got, err)
	}
	if _, err := ParsePeriod("nonsense"); err == nil {
		t.Error("ParsePeriod should reject nonsense")
	}
}

// TestEdition_PublishDateKeepsSourceOffset: the object key embeds the
// publication date, and ERCOT's own "3 August" must not become "4 August" for a
// late-evening publication normalised to UTC.
func TestEdition_PublishDateKeepsSourceOffset(t *testing.T) {
	t.Parallel()
	got, err := parsePublishDate("2026-08-03T22:39:49-05:00")
	if err != nil {
		t.Fatalf("parsePublishDate: %v", err)
	}
	if d := got.Format("2006/01/02"); d != "2026/08/03" {
		t.Errorf("local date = %s, want 2026/08/03 (UTC would give 08/04)", d)
	}
	if d := got.UTC().Format("2006/01/02"); d != "2026/08/04" {
		t.Fatalf("test premise wrong: UTC date is %s", d)
	}
}

func containsFold(s, sub string) bool {
	return len(s) >= len(sub) && (indexFold(s, sub) >= 0)
}

func indexFold(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		match := true
		for j := 0; j < len(sub); j++ {
			a, b := s[i+j], sub[j]
			if 'A' <= a && a <= 'Z' {
				a += 'a' - 'A'
			}
			if 'A' <= b && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
