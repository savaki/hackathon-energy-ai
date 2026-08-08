package ercot

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
)

// MORA fixture files.
//
//   - fixtureMORAResourcePage is a trimmed capture of the live
//     /gridinfo/resource page (2026-08-08) keeping the real markup around the
//     MORA links, the live page's duplicate November 2025 PDF row, the
//     lowercase mora_february2025 filenames, and non-MORA documents that
//     discovery must ignore.
//   - fixtureMORAOct2026 is the genuine October 2026 workbook (published
//     2026-08-07) with the Resource Details sheet trimmed from 1941 rows to 90
//     — keeping the header, the thermal section, the DC ties, planned thermal
//     and wind sections and the tail notes — and the hidden Crystal Ball
//     sheet's opaque blob cleared. Every other sheet is intact, so the
//     stacked headers, merged cells, formatted numbers and narrative blocks
//     this parser must survive are all real.
const (
	fixtureMORAResourcePage = "testdata/mora_resource.html"
	fixtureMORAOct2026      = "testdata/mora_edition_2026_10.xlsx"
)

// ercotRobotsTxt mirrors the live https://www.ercot.com/robots.txt as of
// 2026-08-08 (the entries relevant to this package). The point of using the
// REAL policy in tests: MORA's endpoints (/gridinfo/*, /files/docs/*) must
// pass it with the fetch layer's default enforcement, while the GIS endpoints
// (/misapp, /misdownload) are refused. If ERCOT's policy changes, updating
// this constant re-verifies the compliance posture.
const ercotRobotsTxt = `User-agent: *
Disallow: /content/contours/
Disallow: /misapp
Disallow: /content/gridinfo
Disallow: /misdownload
Disallow: /content/wcm
`

// moraServer builds a test server that mimics ercot.com's shape: the real
// robots.txt policy, the discovery page (with absolute link hosts rewritten to
// the test server), and the October 2026 workbook at its live path.
func moraServer(t *testing.T) (core.Deps, string) {
	t.Helper()
	page := readFixture(t, fixtureMORAResourcePage)
	workbook := readFixture(t, fixtureMORAOct2026)

	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(ercotRobotsTxt))
	})
	mux.HandleFunc("/gridinfo/resource", func(w http.ResponseWriter, r *http.Request) {
		// The fixture holds the live page's absolute www.ercot.com hrefs;
		// point them at this server so fetch jobs resolve here.
		body := strings.ReplaceAll(string(page), "https://www.ercot.com", "http://"+r.Host)
		_, _ = w.Write([]byte(body))
	})
	mux.HandleFunc("/files/docs/2026/08/07/MORA_October2026.xlsx", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
		_, _ = w.Write(workbook)
	})
	// Every other path — including the .pdf links and the older editions —
	// 404s, proving fetch touches only the artifact it was asked for.

	deps, srv := testDeps(t, mux)
	return deps, srv.URL
}

func TestMORA_NameSeedsAndPosture(t *testing.T) {
	t.Parallel()
	c, err := NewMORA(MORAConfig{})
	if err != nil {
		t.Fatalf("NewMORA: %v", err)
	}
	if c.Name() != "ercot.mora" {
		t.Errorf("Name = %q, want ercot.mora", c.Name())
	}
	// The headline contrast with the GIS crawler: this source's endpoints are
	// robots-permitted, so the registry must NOT exclude it from network runs.
	if c.RobotsRestricted() {
		t.Error("RobotsRestricted = true, want false: /gridinfo and /files/docs are robots-allowed (verified 2026-08-08)")
	}
	seeds := c.Seeds()
	if len(seeds) != 1 || seeds[0].Kind != core.KindDiscover {
		t.Fatalf("Seeds = %+v, want one discover job", seeds)
	}
	if seeds[0].ID == "" || seeds[0].ID != c.Seeds()[0].ID {
		t.Error("seed job ID is empty or not deterministic")
	}
	if _, err := NewMORA(MORAConfig{MaxEditions: -1}); err == nil {
		t.Error("NewMORA accepted a negative MaxEditions")
	}
}

func TestParseMORAFilename(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string // "" means not a MORA filename
	}{
		{"MORA_October2026.xlsx", "2026-10"},
		{"MORA_October2026.pdf", "2026-10"},
		{"mora_february2025.xlsx", "2025-02"}, // live lowercase edition (published 2024-12-05)
		{"MORA_January2025", "2025-01"},
		{"MORA_October_2026.xlsx", "2026-10"}, // tolerated separator variant
		{"MORA_Sept2026.xlsx", ""},            // not a full month name
		{"MORA_Junk2026.xlsx", ""},
		{"GIS_Report_July2026.xlsx", ""},
		{"MORA_October26.xlsx", ""},
		{"", ""},
	}
	for _, tc := range cases {
		p, ok := ParseMORAFilename(tc.in)
		if tc.want == "" {
			if ok {
				t.Errorf("ParseMORAFilename(%q) = %s, want rejection", tc.in, p)
			}
			continue
		}
		if !ok || p.String() != tc.want {
			t.Errorf("ParseMORAFilename(%q) = %s ok=%v, want %s", tc.in, p, ok, tc.want)
		}
	}
}

func TestParseMORADiscovery(t *testing.T) {
	t.Parallel()
	body := readFixture(t, fixtureMORAResourcePage)
	eds, err := ParseMORADiscovery(body, MORADiscoveryURL)
	if err != nil {
		t.Fatalf("ParseMORADiscovery: %v", err)
	}
	// The fixture lists four xlsx editions (plus a duplicated Nov 2025 pdf row
	// and two non-MORA documents that must be ignored).
	if len(eds) != 4 {
		t.Fatalf("got %d editions, want 4: %+v", len(eds), eds)
	}
	// Sorted oldest first by outlook month.
	wantPeriods := []string{"2025-02", "2025-11", "2026-09", "2026-10"}
	for i, want := range wantPeriods {
		if got := eds[i].Period.String(); got != want {
			t.Errorf("edition[%d].Period = %s, want %s", i, got, want)
		}
	}

	newest := eds[3]
	if newest.XLSXURL != "https://www.ercot.com/files/docs/2026/08/07/MORA_October2026.xlsx" {
		t.Errorf("newest.XLSXURL = %q", newest.XLSXURL)
	}
	if newest.PDFURL != "https://www.ercot.com/files/docs/2026/08/07/MORA_October2026.pdf" {
		t.Errorf("newest.PDFURL = %q: the companion PDF must be recorded, not fetched", newest.PDFURL)
	}
	// The publish date comes from the URL path, the period from the filename:
	// the two-month gap between them is the live cadence.
	if got := newest.PublishDate.Format("2006-01-02"); got != "2026-08-07" {
		t.Errorf("newest.PublishDate = %s, want 2026-08-07", got)
	}
	// The duplicated Nov 2025 pdf row collapsed into one edition with both URLs.
	nov := eds[1]
	if nov.XLSXURL == "" || nov.PDFURL == "" {
		t.Errorf("Nov 2025 edition lost a URL: %+v", nov)
	}

	if _, err := ParseMORADiscovery([]byte("<html>no links here</html>"), MORADiscoveryURL); !errors.Is(err, ErrNoMORAEditions) {
		t.Errorf("empty page: err = %v, want ErrNoMORAEditions", err)
	}
}

func TestCurrentMORA_RevisionCollapses(t *testing.T) {
	t.Parallel()
	pub := func(y int, m time.Month, d int) time.Time {
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	oct := Period{Year: 2026, Month: time.October}
	eds := []MORAEdition{
		{Period: oct, PublishDate: pub(2026, 8, 7), XLSXURL: "https://x/2026/08/07/MORA_October2026.xlsx"},
		// A mid-month revision of the same outlook month.
		{Period: oct, PublishDate: pub(2026, 8, 18), XLSXURL: "https://x/2026/08/18/MORA_October2026.xlsx"},
		{Period: Period{Year: 2026, Month: time.September}, PublishDate: pub(2026, 7, 2), XLSXURL: "https://x/2026/07/02/MORA_September2026.xlsx"},
	}
	SortMORAEditions(eds)
	got := CurrentMORA(eds)
	if len(got) != 2 {
		t.Fatalf("got %d editions, want 2", len(got))
	}
	if got[1].PublishDate.Day() != 18 {
		t.Errorf("revision did not win: %+v", got[1])
	}
}

// TestMORA_DiscoverThroughRealRobotsPolicy proves the compliance headline: the
// MORA network path runs under the fetch layer's DEFAULT robots enforcement
// against ERCOT's real robots.txt rules. No AllowRobotsDisallowed anywhere —
// the config type does not even have the field.
func TestMORA_DiscoverThroughRealRobotsPolicy(t *testing.T) {
	t.Parallel()
	deps, base := moraServer(t)
	c, err := NewMORA(MORAConfig{DiscoveryURL: base + "/gridinfo/resource"})
	if err != nil {
		t.Fatalf("NewMORA: %v", err)
	}

	res, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(res.NextJobs) != 4 {
		t.Fatalf("discover emitted %d jobs, want 4 fetches: %+v", len(res.NextJobs), res.NextJobs)
	}
	for _, j := range res.NextJobs {
		if j.Kind != core.KindFetch {
			t.Errorf("job kind = %s, want fetch", j.Kind)
		}
		if j.Source != MORASource {
			t.Errorf("job source = %q, want %q", j.Source, MORASource)
		}
		if !strings.HasSuffix(j.Params[ParamXLSXURL], ".xlsx") {
			t.Errorf("fetch job URL = %q, want an .xlsx: the PDF is provenance, not an artifact", j.Params[ParamXLSXURL])
		}
	}
	// Deterministic fan-out: a second discovery produces identical job IDs.
	res2, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("re-discover: %v", err)
	}
	for i := range res.NextJobs {
		if res.NextJobs[i].ID != res2.NextJobs[i].ID {
			t.Errorf("job %d ID changed between runs", i)
		}
	}
}

// TestMORA_GISEndpointsStayRefused pins the other half of the contrast: under
// the very same robots policy that admits MORA, the fetch layer refuses the
// GIS servlet paths for a request with default settings.
func TestMORA_GISEndpointsStayRefused(t *testing.T) {
	t.Parallel()
	deps, base := moraServer(t)
	_, err := deps.HTTP.Do(context.Background(), core.Request{URL: base + "/misapp/servlets/IceDocListJsonWS?reportTypeId=15933"})
	if !errors.Is(err, fetch.ErrRobotsDisallowed) {
		t.Errorf("GET /misapp: err = %v, want fetch.ErrRobotsDisallowed", err)
	}
	_, err = deps.HTTP.Do(context.Background(), core.Request{URL: base + "/gridinfo/resource"})
	if err != nil {
		t.Errorf("GET /gridinfo/resource: %v, want allowed", err)
	}
}

// TestMORA_EndToEnd runs discover -> fetch -> parse against the fixtures and
// then replays each stage to prove idempotency.
func TestMORA_EndToEnd(t *testing.T) {
	t.Parallel()
	deps, base := moraServer(t)
	c, err := NewMORA(MORAConfig{
		DiscoveryURL: base + "/gridinfo/resource",
		// Newest edition only: it is the one the test server actually serves.
		MaxEditions: 1,
	})
	if err != nil {
		t.Fatalf("NewMORA: %v", err)
	}
	ctx := context.Background()

	disc, err := c.Handle(ctx, c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(disc.NextJobs) != 1 {
		t.Fatalf("discover emitted %d jobs, want 1 (MaxEditions=1)", len(disc.NextJobs))
	}

	fetchRes, err := c.Handle(ctx, disc.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(fetchRes.ArtifactKeys) != 1 {
		t.Fatalf("fetch stored %d artifacts, want 1", len(fetchRes.ArtifactKeys))
	}
	key := fetchRes.ArtifactKeys[0]
	if !strings.HasPrefix(key, "raw/ercot/mora/2026/08/07/") || !strings.HasSuffix(key, "-MORA_October2026.xlsx") {
		t.Errorf("artifact key = %q, want raw/ercot/mora/{publish date}/{sha12}-MORA_October2026.xlsx", key)
	}
	meta, err := deps.Store.Meta(ctx, key)
	if err != nil {
		t.Fatalf("meta: %v", err)
	}
	if meta[MetaPeriod] != "2026-10" {
		t.Errorf("artifact period meta = %q, want the OUTLOOK month 2026-10", meta[MetaPeriod])
	}
	if !strings.HasSuffix(meta[MetaPDFURL], "/files/docs/2026/08/07/MORA_October2026.pdf") {
		t.Errorf("pdf_url meta = %q: the companion PDF must be recorded", meta[MetaPDFURL])
	}
	if meta[MetaSourceURL] == "" || meta[MetaFetchedAt] == "" {
		t.Error("artifact is missing source_url/fetched_at provenance metadata")
	}

	// Re-running the same fetch must not re-store: NotModified, same key.
	again, err := c.Handle(ctx, disc.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("re-fetch: %v", err)
	}
	if !again.NotModified || len(again.ArtifactKeys) != 1 || again.ArtifactKeys[0] != key {
		t.Errorf("re-fetch = %+v, want NotModified with the same artifact key", again)
	}

	// A repeated discovery now emits a parse job for the stored edition, not a
	// second fetch.
	disc2, err := c.Handle(ctx, c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("re-discover: %v", err)
	}
	if len(disc2.NextJobs) != 1 || disc2.NextJobs[0].Kind != core.KindParse {
		t.Fatalf("re-discover jobs = %+v, want one parse job", disc2.NextJobs)
	}

	if len(fetchRes.NextJobs) != 1 || fetchRes.NextJobs[0].Kind != core.KindParse {
		t.Fatalf("fetch follow-on = %+v, want one parse job", fetchRes.NextJobs)
	}
	parseRes, err := c.Handle(ctx, fetchRes.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parseRes.RecordCount == 0 {
		t.Fatal("parse emitted no records")
	}

	// Parse idempotency: identical record IDs, identical part keys.
	parseRes2, err := c.Handle(ctx, fetchRes.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	if parseRes2.RecordCount != parseRes.RecordCount {
		t.Errorf("re-parse count %d != %d", parseRes2.RecordCount, parseRes.RecordCount)
	}
	if strings.Join(parseRes2.RecordKeys, ",") != strings.Join(parseRes.RecordKeys, ",") {
		t.Errorf("re-parse keys %v != %v: replays must overwrite in place", parseRes2.RecordKeys, parseRes.RecordKeys)
	}
	ids := func(keys []string) map[string]int {
		out := map[string]int{}
		for _, envs := range readAllRecords(t, deps, keys) {
			for _, e := range envs {
				out[e.RecordID]++
			}
		}
		return out
	}
	first, second := ids(parseRes.RecordKeys), ids(parseRes2.RecordKeys)
	if len(first) != parseRes.RecordCount {
		t.Errorf("record IDs are not unique: %d IDs for %d records", len(first), parseRes.RecordCount)
	}
	for id := range first {
		if second[id] != first[id] {
			t.Error("re-parse changed a RecordID; replays would duplicate instead of upsert")
			break
		}
	}
}

// putMORAArtifact stores the workbook fixture as though a fetch had captured
// it, so parse tests need no network at all.
func putMORAArtifact(t *testing.T, deps core.Deps) (MORAEdition, string) {
	t.Helper()
	e := MORAEdition{
		Period:      Period{Year: 2026, Month: time.October},
		PublishDate: time.Date(2026, 8, 7, 0, 0, 0, 0, ercotZone),
		XLSXURL:     "https://www.ercot.com/files/docs/2026/08/07/MORA_October2026.xlsx",
		PDFURL:      "https://www.ercot.com/files/docs/2026/08/07/MORA_October2026.pdf",
	}
	body := readFixture(t, fixtureMORAOct2026)
	key := MORAArtifactKey(e, contentSum(body))
	meta := map[string]string{
		MetaSourceURL:   e.XLSXURL,
		MetaFetchedAt:   time.Date(2026, 8, 8, 9, 0, 0, 0, time.UTC).Format(timeLayout),
		MetaPublishDate: e.PublishDate.Format(timeLayout),
		MetaPeriod:      e.Period.String(),
		MetaPDFURL:      e.PDFURL,
	}
	if err := deps.Store.Put(context.Background(), key, bytesReader(body), meta); err != nil {
		t.Fatalf("put artifact: %v", err)
	}
	return e, key
}

func TestMORA_ParseWorkbookValues(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	e, key := putMORAArtifact(t, deps)
	c, err := NewMORA(MORAConfig{})
	if err != nil {
		t.Fatalf("NewMORA: %v", err)
	}

	res, err := c.Handle(context.Background(), moraParseJob(e, key), deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	byDataset := readAllRecords(t, deps, res.RecordKeys)
	for _, ds := range []string{DatasetMORAOutlook, DatasetMORACapacity, DatasetMORAResources, DatasetMORAPRRM} {
		if len(byDataset[ds]) == 0 {
			t.Errorf("dataset %s emitted no records", ds)
		}
	}

	// Every record's ObservedAt is the publish date, never the fetch time.
	for ds, envs := range byDataset {
		for _, env := range envs {
			if !env.ObservedAt.Equal(e.PublishDate.UTC().Truncate(0)) && !env.ObservedAt.Equal(e.PublishDate) {
				t.Errorf("%s: ObservedAt = %v, want the publish date %v", ds, env.ObservedAt, e.PublishDate)
			}
			if env.Source != EnvelopeSource {
				t.Errorf("%s: Source = %q, want %q", ds, env.Source, EnvelopeSource)
			}
			break
		}
	}

	// --- mora_outlook: the deterministic scenario stack, values from the live
	// October 2026 edition.
	outlook := map[string]MORAOutlookRecord{}
	for _, env := range byDataset[DatasetMORAOutlook] {
		var r MORAOutlookRecord
		payloadInto(t, env, &r)
		outlook[r.Label] = r
	}
	wantOutlook := map[string]float64{
		"Load Based on Average Weather [1]":                            76696,
		"Total Available Resources (Normal Conditions)":                81734,
		"Total Emergency Resources":                                    5722,
		"Capacity Available for Operating Reserves, Normal Conditions": 8358,
	}
	for label, mw := range wantOutlook {
		got, ok := outlook[label]
		if !ok {
			t.Errorf("outlook: no record for %q", label)
			continue
		}
		if got.MW != mw {
			t.Errorf("outlook %q = %v MW, want %v", label, got.MW, mw)
		}
	}
	if r := outlook["Load Based on Average Weather [1]"]; r.HighestRiskHour != "8:00 p.m., CDT" {
		t.Errorf("HighestRiskHour = %q, want %q", r.HighestRiskHour, "8:00 p.m., CDT")
	}

	// --- mora_capacity: sections and the double "Other" disambiguation.
	type capKey struct {
		section, category string
		occ               int
	}
	capacity := map[capKey]MORACapacityRecord{}
	for _, env := range byDataset[DatasetMORACapacity] {
		var r MORACapacityRecord
		payloadInto(t, env, &r)
		capacity[capKey{r.Section, r.Category, r.Occurrence}] = r
	}
	if r, ok := capacity[capKey{MORASectionOperational, "Thermal", 1}]; !ok {
		t.Error("capacity: no operational Thermal record")
	} else if r.InstalledMW != 89047 || r.AvailableMW != 72254 {
		t.Errorf("operational Thermal = %v/%v, want 89047/72254", r.InstalledMW, r.AvailableMW)
	}
	if r, ok := capacity[capKey{MORASectionTotal, "Total Resources, MW", 1}]; !ok {
		t.Error("capacity: no grand-total record")
	} else {
		// The workbook's cached value for this cell is 194772.49999999997 —
		// Excel displays "194,772", the streaming reader rounds to "194,773".
		// Pinning either side of that half-MW coin flip would couple the test
		// to excelize's formatter, so allow the rounding.
		if r.InstalledMW < 194772 || r.InstalledMW > 194773 {
			t.Errorf("total installed = %v, want 194772-194773", r.InstalledMW)
		}
		if r.AvailableMW != 98719 {
			t.Errorf("total available = %v, want 98719", r.AvailableMW)
		}
	}
	// "Other" appears under both Wind and Energy Storage in the operational
	// block; both must survive with distinct occurrences.
	if _, ok := capacity[capKey{MORASectionOperational, "Other", 1}]; !ok {
		t.Error("capacity: first operational 'Other' row missing")
	}
	if _, ok := capacity[capKey{MORASectionOperational, "Other", 2}]; !ok {
		t.Error("capacity: second operational 'Other' row missing — duplicate labels collapsed")
	}
	if _, ok := capacity[capKey{MORASectionPlanned, "Thermal", 1}]; !ok {
		t.Error("capacity: no planned Thermal record")
	}

	// --- mora_resources: operational, planned and pseudo-unit rows.
	resources := map[string]MORAResourceRecord{}
	for _, env := range byDataset[DatasetMORAResources] {
		var r MORAResourceRecord
		payloadInto(t, env, &r)
		resources[r.UnitName] = r
	}
	if r, ok := resources["COMANCHE PEAK U1"]; !ok {
		t.Error("resources: COMANCHE PEAK U1 missing")
	} else {
		if r.UnitCode != "CPSES_UNIT1" || r.County != "SOMERVELL" || r.Fuel != "NUCLEAR" || r.Zone != "NORTH" {
			t.Errorf("COMANCHE PEAK U1 = %+v", r)
		}
		if r.InstalledMW != 1269 || r.RatingMW != 1222 || r.InServiceYear != 1990 {
			t.Errorf("COMANCHE PEAK U1 MW/year = %v/%v/%d, want 1269/1222/1990", r.InstalledMW, r.RatingMW, r.InServiceYear)
		}
		if r.Section != "Operational Resources (Thermal)" {
			t.Errorf("COMANCHE PEAK U1 section = %q", r.Section)
		}
	}
	// A planned unit has an INR (the GIS join key), no unit code, and a blank
	// installed rating that must be distinguishable from a real zero.
	if r, ok := resources["BASRANCH (TEF)"]; !ok {
		t.Error("resources: planned unit BASRANCH (TEF) missing")
	} else {
		if r.INR != "25INR0008" || r.UnitCode != "" {
			t.Errorf("BASRANCH = %+v, want INR 25INR0008 and no unit code", r)
		}
		if r.InstalledStated {
			t.Error("BASRANCH installed rating is blank in the workbook but recorded as stated")
		}
		if !r.RatingStated || r.RatingMW != 0 {
			t.Errorf("BASRANCH rating = %v stated=%v, want a stated 0", r.RatingMW, r.RatingStated)
		}
	}
	// The DC ties publish no in-service year.
	if r, ok := resources["EAST TIE"]; !ok {
		t.Error("resources: EAST TIE missing")
	} else if r.InServiceYear != 0 || r.InstalledMW != 600 {
		t.Errorf("EAST TIE = %+v, want year 0 and 600 MW", r)
	}
	// Sub-total rows must NOT be emitted: they would double-count.
	if _, ok := resources["Non-Synchronous Ties Total"]; ok {
		t.Error("resources: a published sub-total row was emitted as a unit")
	}

	// --- mora_prrm: 4 tables x 11 percentiles from the untrimmed sheet.
	type prrmKey struct {
		metric string
		pct    int
	}
	prrm := map[prrmKey]MORAPRRMRecord{}
	for _, env := range byDataset[DatasetMORAPRRM] {
		var r MORAPRRMRecord
		payloadInto(t, env, &r)
		prrm[prrmKey{r.Metric, r.Percentile}] = r
	}
	if got := len(byDataset[DatasetMORAPRRM]); got != 44 {
		t.Errorf("prrm: %d records, want 44 (4 tables x 11 percentiles)", got)
	}
	demand50 := MORAPRRMRecord{}
	for k, r := range prrm {
		if strings.HasPrefix(k.metric, "Gross Demand by Hour") && k.pct == 50 {
			demand50 = r
		}
	}
	if !demand50.Hourly || len(demand50.Values) != 24 {
		t.Fatalf("gross demand p50 = %+v, want 24 hourly values", demand50)
	}
	if demand50.Values[0] != 61637 {
		t.Errorf("gross demand p50 HE1 = %v, want 61637", demand50.Values[0])
	}
	outages50, ok := prrm[prrmKey{"Unplanned Thermal Outages-Daily, MW", 50}]
	if !ok {
		t.Fatal("prrm: no daily unplanned-thermal-outages p50 record")
	}
	if outages50.Hourly || len(outages50.Values) != 1 || outages50.Values[0] != 12648 {
		t.Errorf("unplanned outages p50 = %+v, want a single daily value 12648", outages50)
	}
}

func TestMORA_FetchRejectsNonWorkbook(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(ercotRobotsTxt))
	})
	mux.HandleFunc("/files/docs/2026/08/07/MORA_October2026.xlsx", func(w http.ResponseWriter, r *http.Request) {
		// An HTML error page served with 200: a real ERCOT failure mode.
		_, _ = w.Write([]byte("<html>maintenance window</html>"))
	})
	deps, srv := testDeps(t, mux)

	c, _ := NewMORA(MORAConfig{})
	job := moraFetchJob(MORAEdition{
		Period:      Period{Year: 2026, Month: time.October},
		PublishDate: time.Date(2026, 8, 7, 0, 0, 0, 0, ercotZone),
		XLSXURL:     srv.URL + "/files/docs/2026/08/07/MORA_October2026.xlsx",
	}, false)
	_, err := c.Handle(context.Background(), job, deps)
	if err == nil || !strings.Contains(err.Error(), "not an xlsx") {
		t.Errorf("err = %v, want a refusal naming the non-xlsx body", err)
	}
	// Nothing may have been stored.
	keys, lerr := deps.Store.List(context.Background(), moraRawPrefix)
	if lerr != nil {
		t.Fatalf("list: %v", lerr)
	}
	if len(keys) != 0 {
		t.Errorf("a non-workbook was stored under %v", keys)
	}
}

// TestMORA_RobotsChangeSurfacesAsRefusal proves the crawler never overrides
// the fetch layer: if ERCOT were to disallow /files tomorrow, the fetch job
// fails with the robots error surfaced, and nothing is downloaded.
func TestMORA_RobotsChangeSurfacesAsRefusal(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /files\n"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the crawler contacted %s despite a robots disallow", r.URL.Path)
	})
	deps, srv := testDeps(t, mux)

	c, _ := NewMORA(MORAConfig{})
	job := moraFetchJob(MORAEdition{
		Period:      Period{Year: 2026, Month: time.October},
		PublishDate: time.Date(2026, 8, 7, 0, 0, 0, 0, ercotZone),
		XLSXURL:     srv.URL + "/files/docs/2026/08/07/MORA_October2026.xlsx",
	}, false)
	_, err := c.Handle(context.Background(), job, deps)
	if !errors.Is(err, fetch.ErrRobotsDisallowed) {
		t.Errorf("err = %v, want fetch.ErrRobotsDisallowed surfaced", err)
	}
}

func TestMORA_ParseRequiresArtifactKey(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	c, _ := NewMORA(MORAConfig{})
	_, err := c.Handle(context.Background(), core.Job{Source: MORASource, Kind: core.KindParse}, deps)
	if err == nil || !strings.Contains(err.Error(), ParamArtifactKey) {
		t.Errorf("err = %v, want an error naming the missing %q param", err, ParamArtifactKey)
	}
}

func TestMORA_UnknownJobKind(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	c, _ := NewMORA(MORAConfig{})
	_, err := c.Handle(context.Background(), core.Job{Kind: "sideways"}, deps)
	if !errors.Is(err, ErrUnknownJobKind) {
		t.Errorf("err = %v, want ErrUnknownJobKind", err)
	}
}
