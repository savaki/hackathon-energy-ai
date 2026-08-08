package puct_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
	"github.com/matt/energy-crawler/internal/sources/puct"
)

// searchFormPage is what the WRONG daily path answers with: a 200 carrying the
// empty search form and no results table. It is the reason parsing validates
// headers rather than status codes.
const searchFormPage = `<html><body>
<form action="/search/search/" id="searchForm" method="get">
  <input name="ControlNumber"><input name="DateFiledFrom"><input name="DateFiledTo">
</form>
<table><tr><th>Nothing</th></tr><tr><td>here</td></tr></table>
</body></html>`

// dailyServer serves the daily fixture on the correct path and the search form
// on the wrong one, mirroring the live behaviour exactly.
func dailyServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.String())
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case puct.PathDailyFilings:
			_, _ = w.Write(fixture(t, "daily_filings.html"))
		case puct.PathDailyWrong:
			// 200 with the form, NOT an error. This is the trap.
			_, _ = w.Write([]byte(searchFormPage))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func TestDailyCrawler_parsesTheLiveFixture(t *testing.T) {
	t.Parallel()
	srv, _ := dailyServer(t)
	c := puct.NewDailyFilings(puct.DailyConfig{BaseURL: srv.URL})

	filings, err := c.ParseDaily(fixture(t, "daily_filings.html"), srv.URL)
	if err != nil {
		t.Fatalf("ParseDaily: %v", err)
	}
	if len(filings) != 12 {
		t.Fatalf("got %d filings, want 12", len(filings))
	}
	first := filings[0]
	if first.ControlNumber != "35077" || first.ItemNumber != "2541" {
		t.Errorf("first row key = %s/%s, want 35077/2541", first.ControlNumber, first.ItemNumber)
	}
	if first.ItemType != "PRJ" || first.DateFiled != "8/4/2026" || first.UtilityType != "E" {
		t.Errorf("first row = %+v", first)
	}
	if !strings.Contains(first.FilingDescription, "IP Roman, LLC") {
		t.Errorf("description not carried through: %q", first.FilingDescription)
	}
	if !strings.Contains(first.DocumentsURL, "controlNumber=35077") ||
		!strings.Contains(first.DocumentsURL, "itemNumber=2541") {
		t.Errorf("DocumentsURL = %q", first.DocumentsURL)
	}
}

// The 302 trap, in both of its live forms.
func TestDailyCrawler_wrongPathReturnsFormPageAndIsRejected(t *testing.T) {
	t.Parallel()
	c := puct.NewDailyFilings(puct.DailyConfig{})

	_, err := c.ParseDaily([]byte(searchFormPage), "http://example.invalid"+puct.PathDailyWrong)
	if err == nil {
		t.Fatal("parsing the search form page succeeded; it must fail rather than report zero filings")
	}
	if !errors.Is(err, puct.ErrNoResultsTable) {
		t.Fatalf("error = %v, want ErrNoResultsTable", err)
	}
	var nrt *puct.NoResultsTableError
	if !errors.As(err, &nrt) {
		t.Fatalf("error is not *NoResultsTableError: %v", err)
	}
	if !strings.Contains(nrt.Error(), puct.PathDailyWrong) {
		t.Errorf("error does not name the URL: %s", nrt)
	}
	if !strings.Contains(nrt.Error(), "Control Number") {
		t.Errorf("error does not name the expected columns: %s", nrt)
	}
}

func TestDailyCrawler_discoverUsesInitialLookbackWithoutACheckpoint(t *testing.T) {
	t.Parallel()
	state := newMemState()
	deps := testDeps(t, nil, state)
	c := puct.NewDailyFilings(puct.DailyConfig{InitialLookbackDays: 3})

	res, err := c.Handle(context.Background(),
		core.Job{Source: puct.NameDaily, Kind: core.KindDiscover}, deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(res.NextJobs) != 1 {
		t.Fatalf("got %d next jobs, want 1", len(res.NextJobs))
	}
	want := testNow.AddDate(0, 0, -3).Format("2006-01-02")
	if got := res.NextJobs[0].Params["from"]; got != want {
		t.Errorf("from = %s, want %s", got, want)
	}
	if got := res.NextJobs[0].Params["to"]; got != testNow.Format("2006-01-02") {
		t.Errorf("to = %s, want %s", got, testNow.Format("2006-01-02"))
	}
}

func TestDailyCrawler_discoverResumesFromTheCheckpointInclusively(t *testing.T) {
	t.Parallel()
	state := newMemState()
	if err := puct.SaveCheckpoint(context.Background(), state, puct.NameDaily,
		puct.Checkpoint{LastFilingDate: "2026-08-01"}); err != nil {
		t.Fatal(err)
	}
	deps := testDeps(t, nil, state)
	c := puct.NewDailyFilings(puct.DailyConfig{InitialLookbackDays: 30})

	res, err := c.Handle(context.Background(),
		core.Job{Source: puct.NameDaily, Kind: core.KindDiscover}, deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	// Inclusive: the stored date itself is re-queried so a same-day late
	// filing is not lost.
	if got := res.NextJobs[0].Params["from"]; got != "2026-08-01" {
		t.Errorf("from = %s, want 2026-08-01 (inclusive resume)", got)
	}
}

func TestDailyCrawler_discoverClampsAnAncientCheckpoint(t *testing.T) {
	t.Parallel()
	state := newMemState()
	_ = puct.SaveCheckpoint(context.Background(), state, puct.NameDaily,
		puct.Checkpoint{LastFilingDate: "2019-01-01"})
	deps := testDeps(t, nil, state)
	c := puct.NewDailyFilings(puct.DailyConfig{MaxLookbackDays: 10})

	res, err := c.Handle(context.Background(),
		core.Job{Source: puct.NameDaily, Kind: core.KindDiscover}, deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	want := testNow.AddDate(0, 0, -10).Format("2006-01-02")
	if got := res.NextJobs[0].Params["from"]; got != want {
		t.Errorf("from = %s, want clamped %s", got, want)
	}
}

func TestDailyCrawler_corruptCheckpointFallsBackInsteadOfFailing(t *testing.T) {
	t.Parallel()
	state := newMemState()
	_ = state.PutCheckpoint(context.Background(), puct.NameDaily, []byte("{not json"))
	deps := testDeps(t, nil, state)
	c := puct.NewDailyFilings(puct.DailyConfig{InitialLookbackDays: 2})

	res, err := c.Handle(context.Background(),
		core.Job{Source: puct.NameDaily, Kind: core.KindDiscover}, deps)
	if err != nil {
		t.Fatalf("a corrupt checkpoint must not wedge the source: %v", err)
	}
	want := testNow.AddDate(0, 0, -2).Format("2006-01-02")
	if got := res.NextJobs[0].Params["from"]; got != want {
		t.Errorf("from = %s, want %s", got, want)
	}
}

// End-to-end: discover -> fetch -> parse, with the checkpoint advancing only at
// the end.
func TestDailyCrawler_fullRunAdvancesTheCheckpoint(t *testing.T) {
	t.Parallel()
	srv, seen := dailyServer(t)
	store, state := newMemStore(), newMemState()
	deps := testDeps(t, store, state)
	c := puct.NewDailyFilings(puct.DailyConfig{BaseURL: srv.URL})
	ctx := context.Background()

	disc, err := c.Handle(ctx, core.Job{Kind: core.KindDiscover}, deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if state.checkpoint(puct.NameDaily) != "" {
		t.Fatal("discover must not write a checkpoint")
	}

	fetchRes, err := c.Handle(ctx, disc.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(fetchRes.ArtifactKeys) != 1 {
		t.Fatalf("got %d artifacts, want 1", len(fetchRes.ArtifactKeys))
	}
	if !strings.HasPrefix(fetchRes.ArtifactKeys[0], "raw/puct/daily_filing/2026/08/06/") {
		t.Errorf("artifact key %q does not match the documented layout", fetchRes.ArtifactKeys[0])
	}
	if state.checkpoint(puct.NameDaily) != "" {
		t.Fatal("fetch must not write a checkpoint either")
	}
	// The request must have gone to the correct path.
	if len(*seen) == 0 || !strings.HasPrefix((*seen)[0], puct.PathDailyFilings) {
		t.Fatalf("requested %v, want %s first", *seen, puct.PathDailyFilings)
	}

	parseRes, err := c.Handle(ctx, fetchRes.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parseRes.RecordCount != 12 {
		t.Errorf("RecordCount = %d, want 12", parseRes.RecordCount)
	}
	if len(parseRes.RecordKeys) == 0 {
		t.Fatal("no record keys written")
	}
	// The newest filing in the fixture is 8/4/2026.
	var cp puct.Checkpoint
	raw, _ := state.GetCheckpoint(ctx, puct.NameDaily)
	if err := jsonUnmarshal(raw, &cp); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if cp.LastFilingDate != "2026-08-04" {
		t.Errorf("LastFilingDate = %q, want 2026-08-04", cp.LastFilingDate)
	}
	if !cp.LastRun.Equal(testNow) {
		t.Errorf("LastRun = %v, want %v", cp.LastRun, testNow)
	}
}

func TestDailyCrawler_failedParseDoesNotAdvanceTheCheckpoint(t *testing.T) {
	t.Parallel()
	srv, _ := dailyServer(t)
	store, state := newMemStore(), newMemState()
	deps := testDeps(t, store, state)
	c := puct.NewDailyFilings(puct.DailyConfig{BaseURL: srv.URL})
	ctx := context.Background()

	disc, _ := c.Handle(ctx, core.Job{Kind: core.KindDiscover}, deps)
	fetchRes, err := c.Handle(ctx, disc.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}

	// Make the record write fail after the artifact is already stored.
	store.mu.Lock()
	store.putErr = errors.New("disk on fire")
	store.mu.Unlock()

	if _, err := c.Handle(ctx, fetchRes.NextJobs[0], deps); err == nil {
		t.Fatal("expected the parse to fail")
	}
	if got := state.checkpoint(puct.NameDaily); got != "" {
		t.Fatalf("checkpoint advanced to %q despite a failed write; the next run would skip the day", got)
	}
}

func TestDailyCrawler_fetchRejectsTheFormPage(t *testing.T) {
	t.Parallel()
	// A server that answers the CORRECT path with the WRONG body, which is
	// what a site redesign looks like.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(searchFormPage))
	}))
	defer srv.Close()

	deps := testDeps(t, nil, nil)
	c := puct.NewDailyFilings(puct.DailyConfig{BaseURL: srv.URL})
	_, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindFetch,
		Params: map[string]string{"from": "2026-08-01", "to": "2026-08-06"},
	}, deps)
	if !errors.Is(err, puct.ErrNoResultsTable) {
		t.Fatalf("err = %v, want ErrNoResultsTable — a 200 with no table must never be an empty success", err)
	}
}

func TestDailyCrawler_badJobParams(t *testing.T) {
	t.Parallel()
	deps := testDeps(t, nil, nil)
	c := puct.NewDailyFilings(puct.DailyConfig{})
	tests := []struct {
		name string
		job  core.Job
	}{
		{"unknown kind", core.Job{Kind: core.JobKind("nonsense")}},
		{"fetch without dates", core.Job{Kind: core.KindFetch}},
		{"fetch with bad date", core.Job{Kind: core.KindFetch,
			Params: map[string]string{"from": "yesterday", "to": "2026-08-06"}}},
		{"parse without artifact", core.Job{Kind: core.KindParse}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := c.Handle(context.Background(), tt.job, deps); !errors.Is(err, puct.ErrBadJob) {
				t.Errorf("err = %v, want ErrBadJob", err)
			}
		})
	}
}

func TestBuildDailyQuery_formatsDatesTheWayTheEndpointRequires(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 8, 4, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)
	v := puct.BuildDailyQuery(from, to, "E")
	if got := v.Get("DateFiledFrom"); got != "8/4/2026" {
		t.Errorf("DateFiledFrom = %q, want 8/4/2026", got)
	}
	if got := v.Get("DateFiledTo"); got != "8/5/2026" {
		t.Errorf("DateFiledTo = %q, want 8/5/2026", got)
	}
	if got := v.Get("UtilityType"); got != "E" {
		t.Errorf("UtilityType = %q, want E", got)
	}
}

func TestDailyCrawler_seedsAreDeterministic(t *testing.T) {
	t.Parallel()
	a := puct.NewDailyFilings(puct.DailyConfig{}).Seeds()
	b := puct.NewDailyFilings(puct.DailyConfig{}).Seeds()
	if len(a) != 1 || a[0].ID == "" {
		t.Fatalf("seeds = %+v", a)
	}
	if a[0].ID != b[0].ID {
		t.Errorf("seed IDs differ across constructions: %s vs %s", a[0].ID, b[0].ID)
	}
	if a[0].Source != puct.NameDaily || a[0].Kind != core.KindDiscover {
		t.Errorf("seed = %+v", a[0])
	}
}

// Re-parsing the same artifact must produce identical RecordIDs and no
// duplicates, or a replay would double-count every filing.
func TestDailyCrawler_reparseIsIdempotent(t *testing.T) {
	t.Parallel()
	srv, _ := dailyServer(t)
	store, state := newMemStore(), newMemState()
	deps := testDeps(t, store, state)
	c := puct.NewDailyFilings(puct.DailyConfig{BaseURL: srv.URL})
	ctx := context.Background()

	disc, _ := c.Handle(ctx, core.Job{Kind: core.KindDiscover}, deps)
	fetchRes, err := c.Handle(ctx, disc.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	parseJob := fetchRes.NextJobs[0]

	firstIDs := parseAndCollectIDs(t, c, parseJob, deps, store)
	secondIDs := parseAndCollectIDs(t, c, parseJob, deps, store)

	if len(firstIDs) != 12 {
		t.Fatalf("got %d record ids, want 12", len(firstIDs))
	}
	if len(firstIDs) != len(secondIDs) {
		t.Fatalf("re-parse produced %d ids, first pass %d", len(secondIDs), len(firstIDs))
	}
	for i := range firstIDs {
		if firstIDs[i] != secondIDs[i] {
			t.Fatalf("record id %d changed between runs: %s vs %s", i, firstIDs[i], secondIDs[i])
		}
	}
	seen := map[string]bool{}
	for _, id := range firstIDs {
		if seen[id] {
			t.Fatalf("duplicate RecordID %s within one parse", id)
		}
		seen[id] = true
	}
}

// parseAndCollectIDs runs one parse job and returns the RecordIDs it wrote, in
// order.
func parseAndCollectIDs(t *testing.T, c *puct.DailyCrawler, job core.Job, deps core.Deps, store *memStore) []string {
	t.Helper()
	res, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var ids []string
	for _, k := range res.RecordKeys {
		b, ok := store.get(k)
		if !ok {
			t.Fatalf("record key %s not in the store", k)
		}
		envs, err := records.ReadBatch(strings.NewReader(string(b)))
		if err != nil {
			t.Fatalf("ReadBatch(%s): %v", k, err)
		}
		for _, e := range envs {
			ids = append(ids, e.RecordID)
		}
	}
	return ids
}

func TestDailyCrawler_urlUsesTheCorrectPath(t *testing.T) {
	t.Parallel()
	c := puct.NewDailyFilings(puct.DailyConfig{BaseURL: "https://example.invalid"})
	got := c.DailyURL(
		time.Date(2026, 8, 4, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC))
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != puct.PathDailyFilings {
		t.Errorf("path = %q, want %q (NOT %q)", u.Path, puct.PathDailyFilings, puct.PathDailyWrong)
	}
}

// TestDailyCrawler_twoDailyPagesInOnePartitionBothSurvive is the source-level
// regression test for the part-key collision on the daily feed.
//
// The fan-out dimension here is the fetch itself: every daily page captured is
// its own artifact and therefore its own parse job, and parse partitions by the
// artifact's fetched_at. Two pages captured on one day — a scheduled run plus a
// manual catch-up, or a re-fetch after a clamped checkpoint — are two writers
// in the one dt= partition. The batch writer's part counter is per-writer and
// starts at zero, so before parse passed a discriminator both pages wrote
// part-0000 and whichever finished last erased the other.
//
// The assertion is on the object store, never on the returned Result: each
// parse reported its own RecordKeys and RecordCount and returned no error, so
// the loss was invisible from the return values.
func TestDailyCrawler_twoDailyPagesInOnePartitionBothSurvive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newMemStore()
	deps := testDeps(t, store, nil)
	c := puct.NewDailyFilings(puct.DailyConfig{})

	body := fixture(t, "daily_filings.html")
	// One fetch date shared by both artifacts: that is what makes them collide.
	fetchedAt := time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC)

	keys := []string{
		"raw/puct/daily_filing/2026/08/06/aaa111-daily-2026-07-30_2026-08-06.html",
		"raw/puct/daily_filing/2026/08/06/bbb222-daily-2026-08-05_2026-08-06.html",
	}
	for _, k := range keys {
		if err := store.Put(ctx, k, strings.NewReader(string(body)), map[string]string{
			"source_url": "https://interchange.puc.texas.gov/search/filings/",
			"fetched_at": fetchedAt.Format(time.RFC3339),
		}); err != nil {
			t.Fatalf("seed artifact %s: %v", k, err)
		}
	}

	perJob := make([]int, len(keys))
	for i, k := range keys {
		res, err := c.Handle(ctx, core.Job{Kind: core.KindParse,
			Params: map[string]string{"artifact": k}}, deps)
		if err != nil {
			t.Fatalf("parse %s: %v", k, err)
		}
		perJob[i] = res.RecordCount
		if perJob[i] == 0 {
			t.Fatalf("parse of %s emitted no records; the fixture cannot prove anything", k)
		}
	}

	prefix := "records/puct/" + puct.DatasetDailyFiling + "/"
	stored, err := store.List(ctx, prefix)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(stored) != len(keys) {
		t.Fatalf("store holds %d objects (%v), want %d — one daily page overwrote another",
			len(stored), stored, len(keys))
	}

	// Objects surviving is not enough: when two colliding writers emit
	// different part counts the survivor's low-numbered parts overlay the
	// loser's and the partition becomes a silent blend, so count the records.
	var survived int
	for _, k := range stored {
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
	if want := perJob[0] + perJob[1]; survived != want {
		t.Errorf("%d records survived, want %d (%d from page 1 + %d from page 2)",
			survived, want, perJob[0], perJob[1])
	}
}
