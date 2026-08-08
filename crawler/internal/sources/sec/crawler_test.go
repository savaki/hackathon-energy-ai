package sec_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
	"github.com/matt/energy-crawler/internal/sources/sec"
)

var testNow = time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

// searchFetchJob builds the fetch job discover would enqueue for one query
// over one window, so fetch tests control their inputs exactly.
func searchFetchJob(query, phrase, forms, since, until string, extra map[string]string) core.Job {
	params := map[string]string{
		"target": "search",
		"query":  query,
		"phrase": phrase,
		"forms":  forms,
		"since":  since,
		"until":  until,
	}
	for k, v := range extra {
		params[k] = v
	}
	return core.Job{
		ID:     sec.JobID(core.KindFetch, params),
		Source: sec.Source,
		Kind:   core.KindFetch,
		Params: params,
	}
}

func TestName(t *testing.T) {
	t.Parallel()
	if got := sec.New(sec.Config{}).Name(); got != "sec.fts" {
		t.Errorf("Name = %q, want sec.fts", got)
	}
}

func TestSeeds(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	seeds := c.Seeds()
	if len(seeds) != 1 {
		t.Fatalf("Seeds = %d jobs, want 1", len(seeds))
	}
	s := seeds[0]
	if s.Source != sec.Source || s.Kind != core.KindDiscover {
		t.Errorf("seed = %+v", s)
	}
	if s.ID == "" || s.ID != c.Seeds()[0].ID {
		t.Error("seed ID must be deterministic and non-empty")
	}
}

func TestDiscover_freshStateUsesLookback(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, _, _, _, _ := newDeps(testNow)
	res, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(res.NextJobs) != len(sec.DefaultQueries()) {
		t.Fatalf("discover enqueued %d jobs, want one per catalog query (%d)",
			len(res.NextJobs), len(sec.DefaultQueries()))
	}
	wantSince := testNow.AddDate(0, 0, -sec.DefaultLookbackDays).Format("2006-01-02")
	for _, j := range res.NextJobs {
		if j.Kind != core.KindFetch || j.Params["target"] != "search" {
			t.Errorf("job = %+v, want a search fetch", j.Params)
		}
		if j.Params["since"] != wantSince {
			t.Errorf("query %s since = %s, want lookback %s", j.Params["query"], j.Params["since"], wantSince)
		}
		if j.Params["until"] != "2026-08-08" {
			t.Errorf("query %s until = %s", j.Params["query"], j.Params["until"])
		}
		if j.Params["phrase"] == "" || j.Params["forms"] == "" {
			t.Errorf("query %s job is missing phrase or forms: %+v", j.Params["query"], j.Params)
		}
	}
}

func TestDiscover_windowsFromCheckpoint(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, _, _, state, _ := newDeps(testNow)
	s := &sec.CheckpointState{Version: 1, Queries: map[string]sec.Checkpoint{}}
	s.Set(sec.Checkpoint{Query: "combined-cycle", LastFileDate: date(2026, 8, 1)})
	encoded, err := s.Encode()
	if err != nil {
		t.Fatal(err)
	}
	state.checkpoints[sec.Source] = encoded

	res, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	found := false
	for _, j := range res.NextJobs {
		if j.Params["query"] != "combined-cycle" {
			continue
		}
		found = true
		want := date(2026, 8, 1).AddDate(0, 0, -sec.DefaultOverlapDays).Format("2006-01-02")
		if j.Params["since"] != want {
			t.Errorf("checkpointed since = %s, want %s (cursor minus overlap)", j.Params["since"], want)
		}
	}
	if !found {
		t.Fatal("combined-cycle job not enqueued")
	}
}

func TestDiscover_adHocPhrase(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, _, _, _, _ := newDeps(testNow)
	job := core.Job{Source: sec.Source, Kind: core.KindDiscover, Params: map[string]string{
		"phrase": "Blue Ridge Solar, LLC",
	}}
	res, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(res.NextJobs) != 1 {
		t.Fatalf("ad-hoc discover enqueued %d jobs, want 1", len(res.NextJobs))
	}
	p := res.NextJobs[0].Params
	if p["query"] != "adhoc-blue-ridge-solar-llc" {
		t.Errorf("ad-hoc query name = %q", p["query"])
	}
	if p["phrase"] != "Blue Ridge Solar, LLC" {
		t.Errorf("ad-hoc phrase = %q, casing must survive for the exact match", p["phrase"])
	}
	if p["forms"] == "" {
		t.Error("ad-hoc job has no form scope")
	}
}

func TestDiscover_unknownQueryFilterFails(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, _, _, _, _ := newDeps(testNow)
	job := core.Job{Source: sec.Source, Kind: core.KindDiscover, Params: map[string]string{
		"query": "no-such-query",
	}}
	if _, err := c.Handle(context.Background(), job, deps); err == nil {
		t.Fatal("discover accepted an unknown query filter")
	}
}

func TestFetchSearch_storesArtifactAndEnqueuesParse(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, store, ht, _, _ := newDeps(testNow)
	u := sec.SearchQuery{
		Phrase: "interconnection agreement", Forms: []string{"8-K"},
		Since: date(2024, 1, 1), Until: date(2024, 12, 31),
	}.URL(sec.DefaultFTSBase)
	ht.responses[u] = &core.Response{StatusCode: 200, Body: readFixture(t, "fts_window_2024.json")}

	job := searchFetchJob("interconnection-agreement", "interconnection agreement", "8-K",
		"2024-01-01", "2024-12-31", nil)
	res, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(res.ArtifactKeys) != 1 {
		t.Fatalf("ArtifactKeys = %v", res.ArtifactKeys)
	}
	key := res.ArtifactKeys[0]
	if !strings.HasPrefix(key, "raw/sec.fts/fts/2026/08/08/") {
		t.Errorf("artifact key %q does not follow the raw layout", key)
	}
	body, ok := store.get(key)
	if !ok {
		t.Fatal("artifact not stored")
	}
	decoded, err := sec.DecodeResponse(body)
	if err != nil {
		t.Fatalf("stored artifact does not decode: %v", err)
	}
	if len(decoded.Hits.Hits) != 2 {
		t.Errorf("stored %d hits, want 2", len(decoded.Hits.Hits))
	}
	meta, err := store.Meta(context.Background(), key)
	if err != nil || meta["query"] != "interconnection-agreement" || meta["source_url"] != u {
		t.Errorf("artifact metadata = %v, err %v", meta, err)
	}
	if len(res.NextJobs) != 1 || res.NextJobs[0].Kind != core.KindParse {
		t.Fatalf("NextJobs = %+v, want one parse job", res.NextJobs)
	}
	if res.NextJobs[0].Params["artifact"] != key {
		t.Errorf("parse job artifact = %q", res.NextJobs[0].Params["artifact"])
	}

	// A re-run of the identical job is a visible no-op, not a duplicate.
	again, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("re-fetch: %v", err)
	}
	if !again.NotModified {
		t.Error("re-fetch of identical bytes should report NotModified")
	}
}

func TestFetchSearch_pagesToCompletion(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, store, ht, _, _ := newDeps(testNow)

	// Two pages built from a real hit template: a full page of 100, then 3.
	tmpl, err := sec.DecodeResponse(readFixture(t, "fts_interconnection.json"))
	if err != nil {
		t.Fatal(err)
	}
	makePage := func(start, n, total int) []byte {
		hits := make([]sec.Hit, n)
		for i := range n {
			h := tmpl.Hits.Hits[0]
			h.ID = fmt.Sprintf("0000000000-25-%06d:doc%03d.htm", start+i, start+i)
			hits[i] = h
		}
		b, err := json.Marshal(&sec.Response{Hits: sec.HitsEnvelope{
			Total: sec.Total{Value: total, Relation: "eq"}, Hits: hits,
		}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	q := sec.SearchQuery{Phrase: "combined-cycle", Forms: []string{"8-K"},
		Since: date(2026, 5, 10), Until: date(2026, 8, 8)}
	ht.responses[q.URL(sec.DefaultFTSBase)] = &core.Response{StatusCode: 200, Body: makePage(0, sec.PageSize, 103)}
	q.From = sec.PageSize
	ht.responses[q.URL(sec.DefaultFTSBase)] = &core.Response{StatusCode: 200, Body: makePage(100, 3, 103)}

	job := searchFetchJob("combined-cycle", "combined-cycle", "8-K", "2026-05-10", "2026-08-08", nil)
	res, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got := len(ht.requestedURLs()); got != 2 {
		t.Errorf("requested %d pages, want 2: %v", got, ht.requestedURLs())
	}
	body, _ := store.get(res.ArtifactKeys[0])
	decoded, err := sec.DecodeResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded.Hits.Hits) != 103 {
		t.Errorf("merged artifact has %d hits, want 103", len(decoded.Hits.Hits))
	}
}

func TestFetchSearch_truncationIsLoud(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, _, ht, _, lg := newDeps(testNow)
	u := sec.SearchQuery{Phrase: "power purchase agreement", Forms: []string{"8-K"},
		Since: date(2001, 1, 1), Until: date(2026, 8, 8)}.URL(sec.DefaultFTSBase)
	ht.responses[u] = &core.Response{StatusCode: 200, Body: readFixture(t, "fts_truncated.json")}

	job := searchFetchJob("power-purchase-agreement", "power purchase agreement", "8-K",
		"2001-01-01", "2026-08-08", nil)
	res, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !lg.contains("truncated") {
		t.Error("a gte total must produce a truncation warning")
	}
	if !strings.Contains(res.Notes, "WARNING") || !strings.Contains(res.Notes, "narrow the window") {
		t.Errorf("notes should tell the operator the fix: %q", res.Notes)
	}
}

func TestFetchSearch_403NamesThePolicy(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, _, ht, _, _ := newDeps(testNow)
	u := sec.SearchQuery{Phrase: "combined-cycle", Forms: []string{"8-K"},
		Since: date(2026, 5, 10), Until: date(2026, 8, 8)}.URL(sec.DefaultFTSBase)
	ht.responses[u] = &core.Response{StatusCode: 403, Body: []byte(`{"message":"Forbidden"}`)}

	job := searchFetchJob("combined-cycle", "combined-cycle", "8-K", "2026-05-10", "2026-08-08", nil)
	_, err := c.Handle(context.Background(), job, deps)
	if err == nil || !strings.Contains(err.Error(), "User-Agent") {
		t.Errorf("a 403 should point at EDGAR's access policy, got: %v", err)
	}
}

// runFetchAndParse drives one query through fetch and parse, returning the
// parse result and the deps used.
func runFetchAndParse(t *testing.T, c *sec.Crawler, deps core.Deps, ht *stubHTTP,
	query, phrase, forms string, fixture string, extra map[string]string) core.Result {
	t.Helper()
	u := sec.SearchQuery{Phrase: phrase, Forms: strings.Split(forms, ","),
		Since: date(2024, 1, 1), Until: date(2024, 12, 31)}.URL(sec.DefaultFTSBase)
	ht.mu.Lock()
	ht.responses[u] = &core.Response{StatusCode: 200, Body: readFixture(t, fixture)}
	ht.mu.Unlock()

	fetchRes, err := c.Handle(context.Background(),
		searchFetchJob(query, phrase, forms, "2024-01-01", "2024-12-31", extra), deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(fetchRes.NextJobs) != 1 {
		t.Fatalf("fetch enqueued %d jobs, want 1 parse", len(fetchRes.NextJobs))
	}
	parseRes, err := c.Handle(context.Background(), fetchRes.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return parseRes
}

func TestParse_emitsRecordsAndAdvancesCheckpoint(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, store, ht, state, _ := newDeps(testNow)
	res := runFetchAndParse(t, c, deps, ht, "interconnection-agreement", "interconnection agreement",
		"8-K", "fts_window_2024.json", nil)

	if res.RecordCount != 2 {
		t.Fatalf("RecordCount = %d, want 2", res.RecordCount)
	}
	if len(res.RecordKeys) != 1 {
		t.Fatalf("RecordKeys = %v", res.RecordKeys)
	}
	rc, err := store.Get(context.Background(), res.RecordKeys[0])
	if err != nil {
		t.Fatal(err)
	}
	envs, err := records.ReadBatch(rc)
	if err != nil {
		t.Fatalf("ReadBatch: %v", err)
	}
	if len(envs) != 2 {
		t.Fatalf("batch has %d envelopes", len(envs))
	}

	// First hit: Tri-State's Axial Basin Solar PPA exhibit (real capture).
	e := envs[0]
	wantID := records.RecordID(sec.Source, sec.DatasetHits,
		"fts", "interconnection-agreement", "0001637880-24-000021:exhibit101_axialbasinsolar.htm")
	if e.RecordID != wantID {
		t.Errorf("RecordID = %s, want deterministic natural key (query, hit id)", e.RecordID)
	}
	if !e.ObservedAt.Equal(date(2024, 3, 20)) {
		t.Errorf("ObservedAt = %s, want the file_date", e.ObservedAt)
	}
	payload, err := json.Marshal(e.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var rec sec.HitRecord
	if err := json.Unmarshal(payload, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Accession != "0001637880-24-000021" || rec.Document != "exhibit101_axialbasinsolar.htm" {
		t.Errorf("accession/document = %q/%q", rec.Accession, rec.Document)
	}
	if len(rec.Companies) != 1 || rec.Companies[0].CIK != "0001637880" ||
		!strings.HasPrefix(rec.Companies[0].Name, "Tri-State") {
		t.Errorf("companies = %+v", rec.Companies)
	}
	wantURL := "https://www.sec.gov/Archives/edgar/data/1637880/000163788024000021/exhibit101_axialbasinsolar.htm"
	if rec.ArchiveURL != wantURL {
		t.Errorf("ArchiveURL:\n got %s\nwant %s", rec.ArchiveURL, wantURL)
	}

	// Second hit: Con Edison's earnings release — the earnings-call substance
	// this source exists for. Two co-filers, and the parent's display name
	// carries a ticker.
	var rec2 sec.HitRecord
	b2, _ := json.Marshal(envs[1].Payload)
	if err := json.Unmarshal(b2, &rec2); err != nil {
		t.Fatal(err)
	}
	if len(rec2.Companies) != 2 {
		t.Fatalf("companies = %+v, want both co-filers", rec2.Companies)
	}
	if rec2.Companies[0].Ticker != "ED" || rec2.Companies[0].CIK != "0001047862" ||
		rec2.Companies[0].Name != "CONSOLIDATED EDISON INC" {
		t.Errorf("parent parse = %+v", rec2.Companies[0])
	}
	if rec2.Companies[1].CIK != "0000023632" || rec2.Companies[1].Ticker != "" {
		t.Errorf("subsidiary parse = %+v", rec2.Companies[1])
	}

	// The checkpoint advanced to the max file_date in the pull.
	raw, _ := state.GetCheckpoint(context.Background(), sec.Source)
	cps, err := sec.LoadCheckpointState(raw)
	if err != nil {
		t.Fatal(err)
	}
	cp := cps.Get("interconnection-agreement")
	if !cp.LastFileDate.Equal(date(2024, 5, 2)) {
		t.Errorf("cursor = %s, want 2024-05-02", cp.LastFileDate)
	}
	if cp.HitsSeen != 2 {
		t.Errorf("HitsSeen = %d", cp.HitsSeen)
	}
	// No document fan-out unless asked for.
	if len(res.NextJobs) != 0 {
		t.Errorf("parse fanned out %d jobs without fetch_documents", len(res.NextJobs))
	}
}

func TestParse_replayIsByteIdentical(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, store, ht, _, _ := newDeps(testNow)
	res1 := runFetchAndParse(t, c, deps, ht, "interconnection-agreement", "interconnection agreement",
		"8-K", "fts_window_2024.json", nil)
	first, ok := store.get(res1.RecordKeys[0])
	if !ok {
		t.Fatal("no batch stored")
	}
	firstCopy := append([]byte(nil), first...)

	res2 := runFetchAndParse(t, c, deps, ht, "interconnection-agreement", "interconnection agreement",
		"8-K", "fts_window_2024.json", nil)
	if res2.RecordKeys[0] != res1.RecordKeys[0] {
		t.Errorf("replay wrote a different key: %s != %s", res2.RecordKeys[0], res1.RecordKeys[0])
	}
	second, _ := store.get(res2.RecordKeys[0])
	if !bytes.Equal(firstCopy, second) {
		t.Error("replay did not produce byte-identical records")
	}
}

func TestParse_adHocSkipsCheckpoint(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, _, ht, state, _ := newDeps(testNow)
	spec := sec.AdHocQuery("interconnection agreement", []string{"8-K"})
	res := runFetchAndParse(t, c, deps, ht, spec.Name, spec.Phrase, "8-K", "fts_window_2024.json", nil)
	if res.RecordCount != 2 {
		t.Fatalf("RecordCount = %d", res.RecordCount)
	}
	if state.puts != 0 {
		t.Errorf("ad-hoc parse wrote %d checkpoints; its window belongs to the caller", state.puts)
	}
}

func TestParse_fetchDocumentsIsOptInAndBounded(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{MaxDocumentJobs: 1})
	deps, _, ht, _, _ := newDeps(testNow)
	res := runFetchAndParse(t, c, deps, ht, "interconnection-agreement", "interconnection agreement",
		"8-K", "fts_window_2024.json", map[string]string{"fetch_documents": "true"})
	if len(res.NextJobs) != 1 {
		t.Fatalf("document fan-out = %d jobs, want the cap of 1", len(res.NextJobs))
	}
	j := res.NextJobs[0]
	if j.Kind != core.KindFetch || j.Params["target"] != "document" {
		t.Errorf("fan-out job = %+v", j.Params)
	}
	if !strings.HasPrefix(j.Params["url"], "https://www.sec.gov/Archives/edgar/data/") {
		t.Errorf("document URL %q is outside the allowed prefix", j.Params["url"])
	}
	if !strings.Contains(res.Notes, "cap 1") {
		t.Errorf("notes should state the cap: %q", res.Notes)
	}
}

func TestFetchDocument_storesVerbatimAndIsIdempotent(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, store, ht, _, _ := newDeps(testNow)
	u := "https://www.sec.gov/Archives/edgar/data/767404/000095017205002035/was5260ex10-1.txt"
	doc := readFixture(t, "archive_doc.txt")
	ht.responses[u] = &core.Response{StatusCode: 200, Body: doc}

	job := core.Job{Source: sec.Source, Kind: core.KindFetch, Params: map[string]string{
		"target": "document",
		"url":    u,
		"hit":    "0000950172-05-002035:was5260ex10-1.txt",
		"query":  "interconnection-agreement",
	}}
	res, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("fetch document: %v", err)
	}
	if len(res.ArtifactKeys) != 1 {
		t.Fatalf("ArtifactKeys = %v", res.ArtifactKeys)
	}
	stored, _ := store.get(res.ArtifactKeys[0])
	if !bytes.Equal(stored, doc) {
		t.Error("document not stored verbatim")
	}
	meta, _ := store.Meta(context.Background(), res.ArtifactKeys[0])
	if meta["source_url"] != u || meta["hit"] == "" {
		t.Errorf("document metadata = %v", meta)
	}
	if len(res.NextJobs) != 0 {
		t.Errorf("a document fetch must not fan out, got %d jobs", len(res.NextJobs))
	}

	again, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("re-fetch: %v", err)
	}
	if !again.NotModified {
		t.Error("re-fetch of an already-stored document should report NotModified")
	}
}

func TestFetchDocument_refusesForeignURLs(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, _, ht, _, _ := newDeps(testNow)
	for _, u := range []string{
		"https://example.com/edgar/data/1/1/doc.txt",
		"https://www.sec.gov/cgi-bin/browse-edgar?action=getcompany",
		"https://www.sec.gov/Archives/bin/x",
	} {
		job := core.Job{Source: sec.Source, Kind: core.KindFetch, Params: map[string]string{
			"target": "document", "url": u,
		}}
		if _, err := c.Handle(context.Background(), job, deps); err == nil {
			t.Errorf("document fetch accepted %q, outside /Archives/edgar/data/", u)
		}
	}
	if n := len(ht.requestedURLs()); n != 0 {
		t.Errorf("refusal must happen before any request; %d requests made", n)
	}
}

func TestHandle_unknownKind(t *testing.T) {
	t.Parallel()
	c := sec.New(sec.Config{})
	deps, _, _, _, _ := newDeps(testNow)
	job := core.Job{Source: sec.Source, Kind: core.JobKind("mystery")}
	if _, err := c.Handle(context.Background(), job, deps); err == nil {
		t.Fatal("Handle accepted an unknown job kind")
	}
}

func TestJobID_deterministic(t *testing.T) {
	t.Parallel()
	a := sec.JobID(core.KindFetch, map[string]string{"query": "combined-cycle", "since": "2026-05-10"})
	b := sec.JobID(core.KindFetch, map[string]string{"since": "2026-05-10", "query": "combined-cycle"})
	if a != b {
		t.Error("JobID depends on map iteration order")
	}
	if a == sec.JobID(core.KindDiscover, map[string]string{"query": "combined-cycle", "since": "2026-05-10"}) {
		t.Error("JobID does not distinguish job kinds")
	}
}
