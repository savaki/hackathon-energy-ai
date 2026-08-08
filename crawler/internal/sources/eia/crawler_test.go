package eia_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
	"github.com/matt/energy-crawler/internal/sources/eia"
	"github.com/xuri/excelize/v2"
)

// fixtureName is a trimmed copy of the real June 2026 release: real rows, real
// header layout (title on row 1, blank row 2, header on row 3), three sheets.
const fixtureName = "eia860m-june2026-sample.xlsx"

var (
	june2026  = eia.Release{Year: 2026, Month: time.June}
	fetchedAt = time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	testNow   = time.Date(2026, 8, 5, 13, 0, 0, 0, time.UTC)
)

func parseFixture(t *testing.T, c *eia.Crawler, sheet string) (core.Result, *memStore, *testLogger) {
	t.Helper()
	deps, store, _, log := newDeps(testNow)
	res, err := c.ParseWorkbook(context.Background(), eia.ParseInput{
		Body:        readFixture(t, fixtureName),
		Release:     june2026,
		Sheet:       sheet,
		SourceURL:   "https://www.eia.gov/electricity/data/eia860m/xls/june_generator2026.xlsx",
		ArtifactKey: "raw/eia/860m/2026/06/01/abc123def456-june_generator2026.xlsx",
		FetchedAt:   fetchedAt,
	}, deps)
	if err != nil {
		t.Fatalf("ParseWorkbook(%q) error = %v", sheet, err)
	}
	return res, store, log
}

// envelopes reads every record batch a parse wrote, in key order.
func envelopes(t *testing.T, store *memStore) []core.Envelope {
	t.Helper()
	var out []core.Envelope
	for _, k := range store.keys() {
		if !strings.HasPrefix(k, "records/") {
			continue
		}
		b, _ := store.get(k)
		envs, err := records.ReadBatch(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("ReadBatch(%s): %v", k, err)
		}
		out = append(out, envs...)
	}
	return out
}

func payloadOf(t *testing.T, e core.Envelope) map[string]any {
	t.Helper()
	m, ok := e.Payload.(map[string]any)
	if !ok {
		t.Fatalf("payload is %T, want map[string]any after a batch round-trip", e.Payload)
	}
	return m
}

func TestParseWorkbook_findsHeaderOnRowThreeByMarkerNotByConstant(t *testing.T) {
	t.Parallel()
	c := eia.New(eia.Config{BalancingAuthorities: eia.AllBalancingAuthorities})
	res, _, _ := parseFixture(t, c, eia.SheetPlanned)
	if !strings.Contains(res.Notes, "header row 3") {
		t.Errorf("notes = %q, want the resolved header row reported", res.Notes)
	}
	if res.RecordCount == 0 {
		t.Fatal("no records emitted; the header row was not resolved")
	}
}

func TestParseWorkbook_headerRowIsFoundAfterThePublisherMovesIt(t *testing.T) {
	t.Parallel()
	// The regression this guards: a parser that hardcodes row 3 silently emits
	// zero records the month EIA adds a note above the table.
	body := shiftHeaderDown(t, readFixture(t, fixtureName), eia.SheetPlanned, 2)
	deps, _, _, _ := newDeps(testNow)
	c := eia.New(eia.Config{BalancingAuthorities: eia.AllBalancingAuthorities})
	res, err := c.ParseWorkbook(context.Background(), eia.ParseInput{
		Body:      body,
		Release:   june2026,
		Sheet:     eia.SheetPlanned,
		SourceURL: "https://example.invalid/june_generator2026.xlsx",
		FetchedAt: fetchedAt,
	}, deps)
	if err != nil {
		t.Fatalf("ParseWorkbook error = %v", err)
	}
	if !strings.Contains(res.Notes, "header row 5") {
		t.Errorf("notes = %q, want header row 5 after shifting the table down by 2", res.Notes)
	}
	if res.RecordCount == 0 {
		t.Fatal("no records emitted after the header moved")
	}
}

func TestParseWorkbook_defaultConfigKeepsOnlyERCO(t *testing.T) {
	t.Parallel()
	c := eia.New(eia.Config{}) // zero value: Planned sheet, ERCO filter
	res, store, _ := parseFixture(t, c, eia.SheetPlanned)
	envs := envelopes(t, store)
	if len(envs) == 0 {
		t.Fatal("no ERCO records emitted from a fixture that contains ERCO rows")
	}
	if len(envs) != res.RecordCount {
		t.Errorf("RecordCount = %d but %d envelopes were written", res.RecordCount, len(envs))
	}
	for _, e := range envs {
		if got := payloadOf(t, e)["balancing_authority_code"]; got != eia.ERCO {
			t.Errorf("record %s has balancing authority %v, want ERCO", e.RecordID, got)
		}
	}

	// The same fixture with no filter must yield strictly more rows, otherwise
	// the filter is not actually doing anything.
	all := eia.New(eia.Config{BalancingAuthorities: eia.AllBalancingAuthorities})
	_, allStore, _ := parseFixture(t, all, eia.SheetPlanned)
	if len(envelopes(t, allStore)) <= len(envs) {
		t.Error("unfiltered parse did not produce more records than the ERCO-filtered one")
	}
}

func TestParseWorkbook_statusLadderReachesTheRecords(t *testing.T) {
	t.Parallel()
	c := eia.New(eia.Config{BalancingAuthorities: eia.AllBalancingAuthorities})
	_, store, _ := parseFixture(t, c, eia.SheetPlanned)

	seen := map[string]bool{}
	for _, e := range envelopes(t, store) {
		p := payloadOf(t, e)
		code, _ := p["status_code"].(string)
		if code == "" {
			continue
		}
		seen[code] = true
		rank, ok := p["status_rank"].(float64)
		if !ok {
			t.Fatalf("status_rank missing on %s", e.RecordID)
		}
		if want := eia.StatusCode(code).Rank(); int(rank) != want {
			t.Errorf("status_code %q has status_rank %v, want %d", code, rank, want)
		}
		if onLadder, _ := p["status_on_ladder"].(bool); onLadder != (rank > 0) {
			t.Errorf("status_on_ladder %v disagrees with rank %v", onLadder, rank)
		}
		if text, _ := p["status_text"].(string); strings.HasPrefix(text, "(") {
			t.Errorf("status_text %q still carries the code prefix", text)
		}
	}
	// The fixture was built to contain every ladder code.
	for _, code := range eia.LadderCodes() {
		if !seen[string(code)] {
			t.Errorf("status code %q did not appear in the parsed fixture", code)
		}
	}
}

func TestParseWorkbook_coverageBoundariesAreInTheData(t *testing.T) {
	t.Parallel()
	c := eia.New(eia.Config{})
	_, store, _ := parseFixture(t, c, eia.SheetPlanned)
	envs := envelopes(t, store)
	if len(envs) == 0 {
		t.Fatal("no records")
	}
	cov, ok := payloadOf(t, envs[0])["coverage"].(map[string]any)
	if !ok {
		t.Fatal("payload has no coverage object")
	}
	if cov["regime"] != "EIA-860M" {
		t.Errorf("coverage.regime = %v", cov["regime"])
	}
	if cov["minimum_capacity_mw"] != 1.0 {
		t.Errorf("coverage.minimum_capacity_mw = %v, want 1", cov["minimum_capacity_mw"])
	}
	if cov["snapshot"] != true {
		t.Error("coverage.snapshot must record that this is a monthly snapshot")
	}
	if cov["report_month"] != "2026-06" {
		t.Errorf("coverage.report_month = %v", cov["report_month"])
	}
	limits, _ := cov["limits"].([]any)
	if len(limits) == 0 {
		t.Fatal("coverage.limits is empty")
	}
	joined := strings.ToLower(strings.Join(toStrings(limits), " | "))
	for _, must := range []string{"1 mw", "snapshot"} {
		if !strings.Contains(joined, must) {
			t.Errorf("coverage.limits does not mention %q: %s", must, joined)
		}
	}
}

func TestParseWorkbook_coordinatesDistinguishAbsentFromZero(t *testing.T) {
	t.Parallel()
	c := eia.New(eia.Config{BalancingAuthorities: eia.AllBalancingAuthorities})
	_, store, _ := parseFixture(t, c, eia.SheetPlanned)
	withCoords := 0
	for _, e := range envelopes(t, store) {
		p := payloadOf(t, e)
		lat, hasLat := p["latitude"]
		lon, hasLon := p["longitude"]
		if !hasLat || !hasLon {
			continue // omitempty: absent is absent, never 0
		}
		withCoords++
		latF, _ := lat.(float64)
		lonF, _ := lon.(float64)
		if latF < -90 || latF > 90 || lonF < -180 || lonF > 180 {
			t.Errorf("record %s has out-of-range coordinates %v,%v", e.RecordID, lat, lon)
		}
		if latF == 0 && lonF == 0 {
			t.Errorf("record %s has 0,0 coordinates, which must be encoded as absent", e.RecordID)
		}
	}
	if withCoords == 0 {
		t.Fatal("no record carried coordinates; EIA-860M is the coordinate source")
	}
}

func TestParseWorkbook_isIdempotentAcrossRuns(t *testing.T) {
	t.Parallel()
	c := eia.New(eia.Config{})
	res1, store1, _ := parseFixture(t, c, eia.SheetPlanned)
	res2, store2, _ := parseFixture(t, c, eia.SheetPlanned)

	if len(res1.RecordKeys) == 0 {
		t.Fatal("no record keys written")
	}
	if strings.Join(res1.RecordKeys, ",") != strings.Join(res2.RecordKeys, ",") {
		t.Errorf("record keys differ between runs:\n%v\n%v", res1.RecordKeys, res2.RecordKeys)
	}
	for _, k := range res1.RecordKeys {
		a, _ := store1.get(k)
		b, _ := store2.get(k)
		if !bytes.Equal(a, b) {
			t.Errorf("batch %s is not byte-identical between runs", k)
		}
	}

	ids1, ids2 := recordIDs(t, store1), recordIDs(t, store2)
	if len(ids1) != len(ids2) {
		t.Fatalf("record counts differ: %d vs %d", len(ids1), len(ids2))
	}
	seen := map[string]bool{}
	for i := range ids1 {
		if ids1[i] != ids2[i] {
			t.Errorf("record %d id differs: %s vs %s", i, ids1[i], ids2[i])
		}
		if seen[ids1[i]] {
			t.Errorf("duplicate RecordID %s within one parse", ids1[i])
		}
		seen[ids1[i]] = true
	}
}

func TestParseWorkbook_puertoRicoSheetIsNotThePlannedSheet(t *testing.T) {
	t.Parallel()
	c := eia.New(eia.Config{BalancingAuthorities: eia.AllBalancingAuthorities})
	_, national, _ := parseFixture(t, c, eia.SheetPlanned)
	_, pr, _ := parseFixture(t, c, eia.SheetPlannedPR)

	natIDs := map[string]bool{}
	for _, id := range recordIDs(t, national) {
		natIDs[id] = true
	}
	prIDs := recordIDs(t, pr)
	if len(prIDs) == 0 {
		t.Fatal("Planned_PR produced no records; the fixture should contain some")
	}
	for _, id := range prIDs {
		if natIDs[id] {
			t.Errorf("record %s appears in both Planned and Planned_PR", id)
		}
	}
	for _, e := range envelopes(t, pr) {
		if e.Dataset != "generators_planned_pr" {
			t.Errorf("Planned_PR wrote dataset %q, want generators_planned_pr", e.Dataset)
		}
	}
}

func TestParseWorkbook_missingSheetFailsLoudly(t *testing.T) {
	t.Parallel()
	deps, _, _, _ := newDeps(testNow)
	c := eia.New(eia.Config{})
	_, err := c.ParseWorkbook(context.Background(), eia.ParseInput{
		Body:      readFixture(t, fixtureName),
		Release:   june2026,
		Sheet:     "Retired",
		SourceURL: "https://example.invalid/x.xlsx",
		FetchedAt: fetchedAt,
	}, deps)
	if err == nil {
		t.Fatal("parsing a sheet that does not exist must fail, not return zero records")
	}
	if !strings.Contains(err.Error(), "Retired") {
		t.Errorf("error %q does not name the missing sheet", err)
	}
}

func TestParseWorkbook_rejectsGarbageBytes(t *testing.T) {
	t.Parallel()
	deps, _, _, _ := newDeps(testNow)
	c := eia.New(eia.Config{})
	_, err := c.ParseWorkbook(context.Background(), eia.ParseInput{
		Body:      []byte("<html><body>Not a workbook</body></html>"),
		Release:   june2026,
		SourceURL: "https://example.invalid/x.xlsx",
		FetchedAt: fetchedAt,
	}, deps)
	if err == nil {
		t.Fatal("parsing an HTML page as a workbook must fail")
	}
}

func TestParseWorkbook_rejectsInvalidRelease(t *testing.T) {
	t.Parallel()
	deps, _, _, _ := newDeps(testNow)
	c := eia.New(eia.Config{})
	_, err := c.ParseWorkbook(context.Background(), eia.ParseInput{
		Body:      readFixture(t, fixtureName),
		Release:   eia.Release{},
		SourceURL: "https://example.invalid/x.xlsx",
		FetchedAt: fetchedAt,
	}, deps)
	if err == nil {
		t.Fatal("a zero release must be rejected")
	}
}

func TestParseWorkbook_everyRecordCarriesProvenance(t *testing.T) {
	t.Parallel()
	c := eia.New(eia.Config{})
	_, store, _ := parseFixture(t, c, eia.SheetPlanned)
	for _, e := range envelopes(t, store) {
		if e.SourceURL == "" {
			t.Fatalf("record %s has no SourceURL", e.RecordID)
		}
		if e.FetchedAt.IsZero() {
			t.Fatalf("record %s has no FetchedAt", e.RecordID)
		}
		if e.ArtifactKey == "" {
			t.Fatalf("record %s has no ArtifactKey", e.RecordID)
		}
		// ObservedAt is the report month, not the fetch time.
		want := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		if !e.ObservedAt.Equal(want) {
			t.Fatalf("record %s ObservedAt = %s, want %s", e.RecordID, e.ObservedAt, want)
		}
		if e.SchemaVersion != eia.SchemaVersion {
			t.Fatalf("record %s SchemaVersion = %d", e.RecordID, e.SchemaVersion)
		}
	}
}

func TestRelease_fileNameAndArithmetic(t *testing.T) {
	t.Parallel()
	cases := []struct {
		rel  eia.Release
		want string
	}{
		{eia.Release{Year: 2026, Month: time.June}, "june_generator2026.xlsx"},
		{eia.Release{Year: 2026, Month: time.January}, "january_generator2026.xlsx"},
		{eia.Release{Year: 2025, Month: time.December}, "december_generator2025.xlsx"},
	}
	for _, tc := range cases {
		if got := tc.rel.FileName(); got != tc.want {
			t.Errorf("%v.FileName() = %q, want %q", tc.rel, got, tc.want)
		}
	}
	if got := june2026.AddMonths(-1); got != (eia.Release{Year: 2026, Month: time.May}) {
		t.Errorf("AddMonths(-1) = %v", got)
	}
	if got := (eia.Release{Year: 2026, Month: time.January}).AddMonths(-1); got != (eia.Release{Year: 2025, Month: time.December}) {
		t.Errorf("AddMonths across the year boundary = %v", got)
	}
	if _, err := eia.ParseRelease("nonsense"); err == nil {
		t.Error("ParseRelease(nonsense) must fail")
	}
	got, err := eia.ParseRelease(" 2026-06 ")
	if err != nil || got != june2026 {
		t.Errorf("ParseRelease = %v, %v", got, err)
	}
	if (eia.Release{}).Valid() {
		t.Error("the zero release must not be Valid")
	}
}

func TestDiscover_probesNewestFirstAndSkipsSupersededMonths(t *testing.T) {
	t.Parallel()
	deps, _, http, _ := newDeps(testNow) // August 2026
	c := eia.New(eia.Config{LookbackMonths: 4})

	base := eia.DefaultBaseURL
	// August and July are not published yet: EIA answers with a redirect to an
	// HTML index, exactly as observed live.
	for _, m := range []string{"august", "july"} {
		http.responses[base+"/"+m+"_generator2026.xlsx"] = &core.Response{
			StatusCode: 200,
			FinalURL:   "https://www.eia.gov/electricity/",
			Headers:    map[string]string{"Content-Type": "text/html; charset=UTF-8"},
		}
	}
	http.responses[base+"/june_generator2026.xlsx"] = &core.Response{
		StatusCode: 200,
		Headers: map[string]string{
			"Content-Type": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		},
	}

	res, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("discover error = %v", err)
	}
	if len(res.NextJobs) != 1 {
		t.Fatalf("discover enqueued %d jobs, want 1", len(res.NextJobs))
	}
	job := res.NextJobs[0]
	if job.Kind != core.KindFetch {
		t.Errorf("next job kind = %q, want fetch", job.Kind)
	}
	if got := job.Params[eia.ParamRelease]; got != "2026-06" {
		t.Errorf("release = %q, want 2026-06", got)
	}

	urls := http.requestedURLs()
	if len(urls) != 3 {
		t.Fatalf("probed %d URLs, want 3 (Aug, Jul, Jun): %v", len(urls), urls)
	}
	if !strings.Contains(urls[0], "august") || !strings.Contains(urls[2], "june") {
		t.Errorf("probe order = %v, want newest first", urls)
	}
	for i, m := range http.methods() {
		if m != "HEAD" {
			t.Errorf("probe %d used %s; discovery must not download a 14 MB workbook", i, m)
		}
	}
}

func TestDiscover_failsLoudlyWhenNothingIsPublished(t *testing.T) {
	t.Parallel()
	deps, _, _, _ := newDeps(testNow)
	c := eia.New(eia.Config{LookbackMonths: 3})
	res, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err == nil {
		t.Fatal("discovery that finds nothing must return an error, not an empty success")
	}
	if !strings.Contains(res.Notes, "probed") {
		t.Errorf("notes = %q, want the probe trail for debugging", res.Notes)
	}
}

func TestDiscover_honoursAForcedRelease(t *testing.T) {
	t.Parallel()
	deps, _, http, _ := newDeps(testNow)
	c := eia.New(eia.Config{})
	job := c.Seeds()[0]
	job.Params = map[string]string{eia.ParamRelease: "2025-11"}

	res, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("discover error = %v", err)
	}
	if len(res.NextJobs) != 1 || res.NextJobs[0].Params[eia.ParamRelease] != "2025-11" {
		t.Fatalf("forced release not honoured: %+v", res.NextJobs)
	}
	if got := len(http.requestedURLs()); got != 0 {
		t.Errorf("a forced release made %d network calls, want 0", got)
	}
	if _, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindDiscover, Params: map[string]string{eia.ParamRelease: "garbage"},
	}, deps); err == nil {
		t.Error("a malformed forced release must be rejected")
	}
}

func TestFetch_rejectsAnHTMLPageServedUnderAnXlsxURL(t *testing.T) {
	t.Parallel()
	deps, store, http, _ := newDeps(testNow)
	c := eia.New(eia.Config{})
	u := eia.DefaultBaseURL + "/may_generator2026.xlsx"
	http.responses[u] = &core.Response{
		StatusCode: 200,
		FinalURL:   "https://www.eia.gov/electricity/",
		Headers:    map[string]string{"Content-Type": "text/html; charset=UTF-8"},
		Body:       []byte("<!DOCTYPE html><html>...</html>"),
	}

	_, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindFetch,
		Params: map[string]string{eia.ParamRelease: "2026-05", eia.ParamURL: u},
	}, deps)
	if !errors.Is(err, eia.ErrNotAWorkbook) {
		t.Fatalf("error = %v, want one wrapping ErrNotAWorkbook", err)
	}
	if len(store.keys()) != 0 {
		t.Errorf("an HTML page was stored as an artifact: %v", store.keys())
	}
}

func TestFetch_storesWorkbookAndEnqueuesOneParsePerSheet(t *testing.T) {
	t.Parallel()
	deps, store, http, _ := newDeps(testNow)
	c := eia.New(eia.Config{Sheets: []string{eia.SheetPlanned, eia.SheetOperating}})
	u := eia.DefaultBaseURL + "/june_generator2026.xlsx"
	body := readFixture(t, fixtureName)
	http.responses[u] = &core.Response{
		StatusCode: 200,
		Headers:    map[string]string{"Content-Type": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		Body:       body,
		FetchedAt:  fetchedAt,
	}

	res, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindFetch,
		Params: map[string]string{eia.ParamRelease: "2026-06", eia.ParamURL: u},
	}, deps)
	if err != nil {
		t.Fatalf("fetch error = %v", err)
	}
	if len(res.ArtifactKeys) != 1 {
		t.Fatalf("artifact keys = %v", res.ArtifactKeys)
	}
	key := res.ArtifactKeys[0]
	if !strings.HasPrefix(key, "raw/eia/860m/2026/06/01/") || !strings.HasSuffix(key, "june_generator2026.xlsx") {
		t.Errorf("artifact key %q does not follow the documented layout", key)
	}
	got, ok := store.get(key)
	if !ok || !bytes.Equal(got, body) {
		t.Error("the workbook was not stored verbatim")
	}
	meta, err := store.Meta(context.Background(), key)
	if err != nil {
		t.Fatalf("Meta: %v", err)
	}
	if meta["source_url"] != u || meta["fetched_at"] == "" {
		t.Errorf("artifact metadata is missing provenance: %v", meta)
	}
	if len(res.NextJobs) != 2 {
		t.Fatalf("enqueued %d parse jobs, want one per configured sheet", len(res.NextJobs))
	}
	sheets := map[string]bool{}
	for _, j := range res.NextJobs {
		if j.Kind != core.KindParse {
			t.Errorf("next job kind = %q", j.Kind)
		}
		if j.Params[eia.ParamArtifact] != key {
			t.Errorf("parse job does not reference the artifact")
		}
		if j.ID == "" {
			t.Error("parse job has no deterministic ID")
		}
		sheets[j.Params[eia.ParamSheet]] = true
	}
	if !sheets[eia.SheetPlanned] || !sheets[eia.SheetOperating] {
		t.Errorf("parse jobs cover %v, want both configured sheets", sheets)
	}
}

func TestFetch_reFetchingAStoredArtifactIsANotModifiedNoOp(t *testing.T) {
	t.Parallel()
	deps, store, http, _ := newDeps(testNow)
	c := eia.New(eia.Config{})
	u := eia.DefaultBaseURL + "/june_generator2026.xlsx"
	http.responses[u] = &core.Response{
		StatusCode: 200,
		Headers:    map[string]string{"Content-Type": "application/octet-stream"},
		Body:       readFixture(t, fixtureName),
		FetchedAt:  fetchedAt,
	}
	job := core.Job{Kind: core.KindFetch, Params: map[string]string{eia.ParamRelease: "2026-06", eia.ParamURL: u}}

	first, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	if first.NotModified {
		t.Error("the first fetch must not report NotModified")
	}
	before := len(store.keys())

	second, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("second fetch: %v", err)
	}
	if !second.NotModified {
		t.Error("re-fetching an already-stored artifact must report NotModified")
	}
	if len(store.keys()) != before {
		t.Error("the second fetch wrote a duplicate object")
	}
	if len(second.NextJobs) == 0 {
		t.Error("a NotModified fetch must still allow a re-parse to be scheduled")
	}
}

func TestHandle_rejectsAnUnknownJobKind(t *testing.T) {
	t.Parallel()
	deps, _, _, _ := newDeps(testNow)
	c := eia.New(eia.Config{})
	if _, err := c.Handle(context.Background(), core.Job{Kind: "sideways"}, deps); err == nil {
		t.Fatal("an unsupported job kind must be an error")
	}
}

func TestParse_recoversProvenanceFromArtifactMetadata(t *testing.T) {
	t.Parallel()
	deps, store, _, _ := newDeps(testNow)
	c := eia.New(eia.Config{})
	key := "raw/eia/860m/2026/06/01/deadbeefcafe-june_generator2026.xlsx"
	u := "https://www.eia.gov/electricity/data/eia860m/xls/june_generator2026.xlsx"
	if err := store.Put(context.Background(), key, bytes.NewReader(readFixture(t, fixtureName)),
		map[string]string{"source_url": u, "fetched_at": fetchedAt.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}

	// The parse job carries only the artifact key: provenance must come from
	// the object metadata, which is the point of ObjectStore.Meta.
	res, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindParse,
		Params: map[string]string{
			eia.ParamRelease:  "2026-06",
			eia.ParamArtifact: key,
			eia.ParamSheet:    eia.SheetPlanned,
		},
	}, deps)
	if err != nil {
		t.Fatalf("parse error = %v", err)
	}
	if res.RecordCount == 0 {
		t.Fatal("no records")
	}
	for _, e := range envelopes(t, store) {
		if e.SourceURL != u {
			t.Errorf("SourceURL = %q, want it recovered from metadata", e.SourceURL)
		}
		if !e.FetchedAt.Equal(fetchedAt) {
			t.Errorf("FetchedAt = %s, want %s from metadata", e.FetchedAt, fetchedAt)
		}
	}
}

func TestParse_requiresAnArtifactKey(t *testing.T) {
	t.Parallel()
	deps, _, _, _ := newDeps(testNow)
	c := eia.New(eia.Config{})
	_, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindParse,
		Params: map[string]string{eia.ParamRelease: "2026-06"},
	}, deps)
	if err == nil || !strings.Contains(err.Error(), eia.ParamArtifact) {
		t.Fatalf("error = %v, want one naming the missing artifact param", err)
	}
}

func TestJobID_isDeterministicAndOrderIndependent(t *testing.T) {
	t.Parallel()
	a := eia.JobID(core.KindFetch, map[string]string{"release": "2026-06", "url": "u"})
	b := eia.JobID(core.KindFetch, map[string]string{"url": "u", "release": "2026-06"})
	if a != b {
		t.Errorf("JobID depends on map iteration order: %s != %s", a, b)
	}
	if c := eia.JobID(core.KindParse, map[string]string{"release": "2026-06", "url": "u"}); c == a {
		t.Error("JobID does not distinguish job kinds")
	}
	if d := eia.JobID(core.KindFetch, map[string]string{"release": "2026-05", "url": "u"}); d == a {
		t.Error("JobID does not distinguish params")
	}
}

func TestNew_zeroConfigIsTheVerifiedProductionConfig(t *testing.T) {
	t.Parallel()
	c := eia.New(eia.Config{})
	if got := c.Name(); got != eia.Source {
		t.Errorf("Name() = %q", got)
	}
	if got := c.URLFor(june2026); got != eia.DefaultBaseURL+"/june_generator2026.xlsx" {
		t.Errorf("URLFor = %q", got)
	}
	seeds := c.Seeds()
	if len(seeds) != 1 || seeds[0].Kind != core.KindDiscover || seeds[0].Source != eia.Source {
		t.Errorf("Seeds() = %+v", seeds)
	}
	if seeds[0].ID == "" {
		t.Error("seed job has no deterministic ID")
	}
	// Negative and absurd values must degrade to defaults, not break the crawler.
	if eia.New(eia.Config{LookbackMonths: -5, MaxWarningsLogged: -1, BaseURL: "https://x.invalid/"}).
		URLFor(june2026) != "https://x.invalid/june_generator2026.xlsx" {
		t.Error("BaseURL trailing slash not handled")
	}
}

func TestDataset_namesAreStableAndSheetDerived(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		eia.SheetPlanned:        "generators_planned",
		eia.SheetOperating:      "generators_operating",
		eia.SheetPlannedPR:      "generators_planned_pr",
		"Canceled or Postponed": "generators_canceled_or_postponed",
	}
	for sheet, want := range cases {
		if got := eia.Dataset(sheet); got != want {
			t.Errorf("Dataset(%q) = %q, want %q", sheet, got, want)
		}
	}
}

// --- helpers -------------------------------------------------------------

func recordIDs(t *testing.T, store *memStore) []string {
	t.Helper()
	var out []string
	for _, e := range envelopes(t, store) {
		out = append(out, e.RecordID)
	}
	return out
}

func toStrings(v []any) []string {
	out := make([]string, 0, len(v))
	for _, x := range v {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// shiftHeaderDown rewrites a workbook so the given sheet's table starts n rows
// lower, simulating the publisher inserting notes above it. It uses excelize
// directly rather than internal/parse/xlsx, which is read-only by design.
func shiftHeaderDown(t *testing.T, body []byte, sheet string, n int) []byte {
	t.Helper()
	in, err := excelize.OpenReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close() //nolint:errcheck // test helper
	rows, err := in.GetRows(sheet)
	if err != nil {
		t.Fatal(err)
	}

	out := excelize.NewFile()
	defer out.Close() //nolint:errcheck // test helper
	out.SetSheetName("Sheet1", sheet)

	write := func(rowIdx int, values []string) {
		cells := make([]any, len(values))
		for i, v := range values {
			cells[i] = v
		}
		cell, err := excelize.CoordinatesToCellName(1, rowIdx+1)
		if err != nil {
			t.Fatal(err)
		}
		if err := out.SetSheetRow(sheet, cell, &cells); err != nil {
			t.Fatal(err)
		}
	}
	write(0, rows[0]) // keep the title row where it is
	for i := range n {
		write(1+i, []string{"An explanatory note EIA added this month"})
	}
	for i, r := range rows[1:] {
		write(1+n+i, r)
	}

	var buf bytes.Buffer
	if err := out.Write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestParseWorkbook_twoReleasesInOneFetchPartitionBothSurvive is the
// source-level regression test for the part-key collision.
//
// The fan-out dimension is the release. Each monthly workbook is fetched and
// parsed as its own job, but the dt= partition is the *fetch* date, not the
// report month, so a backfill that pulls several releases on one day writes
// them all into one partition of one dataset. The batch writer's part counter
// is per-writer and starts at zero, so before ParseWorkbook passed a
// discriminator every release wrote part-0000 and a backfill kept only whichever
// release happened to finish last.
//
// It asserts on the object store, not on the returned Result: both parses
// reported their own RecordKeys and RecordCount and succeeded, so nothing in
// the return values or the logs showed that a release had been erased.
func TestParseWorkbook_twoReleasesInOneFetchPartitionBothSurvive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	deps, store, _, _ := newDeps(testNow)
	c := eia.New(eia.Config{BalancingAuthorities: eia.AllBalancingAuthorities})
	body := readFixture(t, fixtureName)

	// Two releases pulled in one backfill run: different artifacts, one fetch
	// date, one sheet, hence one partition of one dataset.
	releases := []struct {
		release     eia.Release
		artifactKey string
	}{
		{eia.Release{Year: 2026, Month: time.May},
			"raw/eia/860m/2026/05/01/aaa111-may_generator2026.xlsx"},
		{eia.Release{Year: 2026, Month: time.June},
			"raw/eia/860m/2026/06/01/bbb222-june_generator2026.xlsx"},
	}
	perRelease := make([]int, len(releases))
	for i, r := range releases {
		res, err := c.ParseWorkbook(ctx, eia.ParseInput{
			Body:        body,
			Release:     r.release,
			Sheet:       eia.SheetPlanned,
			SourceURL:   "https://www.eia.gov/electricity/data/eia860m/xls/" + r.release.ReportMonth() + ".xlsx",
			ArtifactKey: r.artifactKey,
			FetchedAt:   fetchedAt,
		}, deps)
		if err != nil {
			t.Fatalf("ParseWorkbook(%s): %v", r.release.ReportMonth(), err)
		}
		perRelease[i] = res.RecordCount
		if perRelease[i] == 0 {
			t.Fatalf("release %s emitted no records; the fixture cannot prove anything",
				r.release.ReportMonth())
		}
	}

	prefix := "records/" + eia.Source + "/" + eia.Dataset(eia.SheetPlanned) + "/"
	keys, err := store.List(ctx, prefix)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(keys) != len(releases) {
		t.Fatalf("store holds %d objects (%v), want %d — one release overwrote another",
			len(keys), keys, len(releases))
	}

	// Surviving objects are not the same as surviving records: two colliding
	// writers with different part counts leave a partition that is a blend of
	// two releases, so the envelopes are counted back out.
	var survived int
	for _, k := range keys {
		b, ok := store.get(k)
		if !ok {
			t.Fatalf("key %s listed but not readable", k)
		}
		envs, err := records.ReadBatch(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("ReadBatch %s: %v", k, err)
		}
		survived += len(envs)
	}
	if want := perRelease[0] + perRelease[1]; survived != want {
		t.Errorf("%d records survived, want %d (%d from %s + %d from %s)",
			survived, want,
			perRelease[0], releases[0].release.ReportMonth(),
			perRelease[1], releases[1].release.ReportMonth())
	}
}
