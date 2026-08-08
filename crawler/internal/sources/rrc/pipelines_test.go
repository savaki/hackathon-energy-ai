package rrc_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/rrc"
)

// tpmsFeature builds one minimal ArcGIS feature.
func tpmsFeature(id int64, commodity string, modMS int64) map[string]any {
	return map[string]any{
		"attributes": map[string]any{
			"TPMS_ID":    id,
			"T4PERMIT":   "05635",
			"OPER_NM":    "TEST OPERATOR",
			"COMMODITY1": commodity,
			"COUNTY":     "219",
			"STATUS_CD":  "I",
			"MODDATE":    modMS,
		},
	}
}

// tpmsServer emulates the layer's query endpoint with a fixed feature set,
// honouring resultOffset/resultRecordCount and setting exceededTransferLimit
// exactly as ArcGIS does.
func tpmsServer(t *testing.T, features []map[string]any) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("f") != "json" || q.Get("returnGeometry") != "false" || q.Get("where") == "" {
			t.Errorf("query missing required params: %s", r.URL.RawQuery)
		}
		offset, _ := strconv.Atoi(q.Get("resultOffset"))
		count, _ := strconv.Atoi(q.Get("resultRecordCount"))
		if count <= 0 {
			count = len(features)
		}
		end := min(offset+count, len(features))
		page := []map[string]any{}
		if offset < len(features) {
			page = features[offset:end]
		}
		body := map[string]any{"features": page}
		if end < len(features) && len(page) == count {
			body["exceededTransferLimit"] = true
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(ts.Close)
	return ts
}

// TestPipelinesCrawler_endToEnd drives discover → paged fetch with a
// continuation job → parse, then checks the MODDATE cursor and the second
// discover's incremental where clause.
func TestPipelinesCrawler_endToEnd(t *testing.T) {
	ctx := context.Background()
	mod := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	features := []map[string]any{
		tpmsFeature(101, "NGG", mod),
		tpmsFeature(102, "CRL", mod-1000),
		tpmsFeature(103, "NGT", mod+5000),
	}
	ts := tpmsServer(t, features)

	store := newMemStore()
	state := newMemState()
	deps := testDeps(t, store, state)
	c := rrc.NewPipelines(rrc.PipelinesConfig{
		QueryURL:       ts.URL + "/query",
		PageSize:       2,
		MaxPagesPerJob: 1,
	})

	// Discover with no checkpoint: full backfill.
	seeds := c.Seeds()
	res, err := c.Handle(ctx, seeds[0], deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(res.NextJobs) != 1 || res.NextJobs[0].Params[rrc.ParamWhere] != "1=1" {
		t.Fatalf("discover = %+v", res.NextJobs)
	}

	// Fetch page 1: two segments, a parse job and a continuation fetch job.
	res, err = c.Handle(ctx, res.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("fetch page 1: %v", err)
	}
	if len(res.ArtifactKeys) != 1 {
		t.Fatalf("page 1 artifacts = %v", res.ArtifactKeys)
	}
	var parseJobs, fetchJobs []core.Job
	for _, j := range res.NextJobs {
		switch j.Kind {
		case core.KindParse:
			parseJobs = append(parseJobs, j)
		case core.KindFetch:
			fetchJobs = append(fetchJobs, j)
		}
	}
	if len(parseJobs) != 1 || len(fetchJobs) != 1 {
		t.Fatalf("page 1 next jobs = %+v", res.NextJobs)
	}
	if fetchJobs[0].Params[rrc.ParamOffset] != "2" {
		t.Errorf("continuation offset = %q, want 2", fetchJobs[0].Params[rrc.ParamOffset])
	}

	// Fetch page 2 (continuation): one segment, no further continuation.
	res2, err := c.Handle(ctx, fetchJobs[0], deps)
	if err != nil {
		t.Fatalf("fetch page 2: %v", err)
	}
	for _, j := range res2.NextJobs {
		if j.Kind == core.KindFetch {
			t.Errorf("unexpected continuation after final page: %+v", j)
		}
		if j.Kind == core.KindParse {
			parseJobs = append(parseJobs, j)
		}
	}

	// Parse both pages, out of order — the cursor must still end at the max.
	for i := len(parseJobs) - 1; i >= 0; i-- {
		if _, err := c.Handle(ctx, parseJobs[i], deps); err != nil {
			t.Fatalf("parse %d: %v", i, err)
		}
	}
	envs := store.recordsUnder(t, "records/rrc/pipelines/")
	if len(envs) != 3 {
		t.Fatalf("records = %d, want 3", len(envs))
	}

	var gasSegments int
	for _, e := range envs {
		var seg rrc.PipelineSegment
		remarshal(t, e.Payload, &seg)
		if seg.IsGas() {
			gasSegments++
		}
		if !e.ObservedAt.Equal(seg.ModifiedAt) {
			t.Errorf("segment %d ObservedAt %v != ModifiedAt %v", seg.TPMSID, e.ObservedAt, seg.ModifiedAt)
		}
	}
	if gasSegments != 2 {
		t.Errorf("gas segments = %d, want 2 (NGG + NGT)", gasSegments)
	}

	// Second discover: the where clause is now incremental, one day behind the
	// max MODDATE observed.
	res, err = c.Handle(ctx, seeds[0], deps)
	if err != nil {
		t.Fatalf("re-discover: %v", err)
	}
	where := res.NextJobs[0].Params[rrc.ParamWhere]
	wantSince := time.UnixMilli(mod + 5000).UTC().Add(-24 * time.Hour).Format("2006-01-02 15:04:05")
	if where != fmt.Sprintf("MODDATE >= TIMESTAMP '%s'", wantSince) {
		t.Errorf("incremental where = %q, want cursor %s", where, wantSince)
	}
}

// TestPipelinesCrawler_parseFixture pins the attribute decoding against a
// verbatim capture of the live layer's response.
func TestPipelinesCrawler_parseFixture(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	state := newMemState()
	deps := testDeps(t, store, state)

	const key = "raw/rrc/pipelines/2026/08/08/abcdef123456-tpms-offset-0000000.json"
	if err := store.Put(ctx, key, strings.NewReader(string(loadFixture(t, "tpms_page.json"))), map[string]string{
		"source_url": "https://gis.rrc.texas.gov/server/rest/services/rrc_public/tpms/MapServer/0/query?resultOffset=0",
		"fetched_at": "2026-08-08T15:00:00Z",
		"dataset":    rrc.DatasetPipelines,
	}); err != nil {
		t.Fatal(err)
	}

	c := rrc.NewPipelines(rrc.PipelinesConfig{})
	res, err := c.Handle(ctx, core.Job{
		Source: rrc.PipelinesName,
		Kind:   core.KindParse,
		Params: map[string]string{rrc.ParamArtifactKey: key},
	}, deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if res.RecordCount != 3 {
		t.Fatalf("RecordCount = %d, want 3", res.RecordCount)
	}

	envs := store.recordsUnder(t, "records/rrc/pipelines/")
	var seg rrc.PipelineSegment
	remarshal(t, envs[0].Payload, &seg)
	if seg.TPMSID != 1726250 || seg.T4Permit != "05635" || seg.OperatorName != "HILCORP ENERGY COMPANY" {
		t.Errorf("segment = %+v", seg)
	}
	if seg.Commodity != "CO2" || seg.IsGas() {
		t.Errorf("CO2 segment classified as gas: %+v", seg)
	}
	if seg.CountyCode != "219" || seg.StatusCode != "I" || seg.DiameterInches != 8.63 {
		t.Errorf("segment attributes = %+v", seg)
	}
	wantMod := time.UnixMilli(1782919998000).UTC()
	if !seg.ModifiedAt.Equal(wantMod) {
		t.Errorf("ModifiedAt = %v, want %v", seg.ModifiedAt, wantMod)
	}

	// The cursor advanced to the fixture's MODDATE and never rewinds.
	raw, _ := state.GetCheckpoint(ctx, rrc.PipelinesName)
	if !strings.Contains(string(raw), "1782919998000") {
		t.Errorf("checkpoint = %s", raw)
	}
}

// TestPipelinesCrawler_serverError: an ArcGIS error object arrives with HTTP
// 200 and must be treated as a failure, not stored as an empty page.
func TestPipelinesCrawler_serverError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Failed to execute query."}}`))
	}))
	t.Cleanup(ts.Close)

	deps := testDeps(t, nil, nil)
	c := rrc.NewPipelines(rrc.PipelinesConfig{QueryURL: ts.URL + "/query"})
	_, err := c.Handle(context.Background(), core.Job{
		Source: rrc.PipelinesName,
		Kind:   core.KindFetch,
		Params: map[string]string{rrc.ParamWhere: "1=1", rrc.ParamOffset: "0"},
	}, deps)
	if err == nil || !strings.Contains(err.Error(), "server error 400") {
		t.Fatalf("err = %v, want ArcGIS server error", err)
	}
}

// TestPipelinesCrawler_emptyResult is a success, reported honestly.
func TestPipelinesCrawler_emptyResult(t *testing.T) {
	ts := tpmsServer(t, nil)
	deps := testDeps(t, nil, nil)
	c := rrc.NewPipelines(rrc.PipelinesConfig{QueryURL: ts.URL + "/query"})
	res, err := c.Handle(context.Background(), core.Job{
		Source: rrc.PipelinesName,
		Kind:   core.KindFetch,
		Params: map[string]string{rrc.ParamWhere: "1=1", rrc.ParamOffset: "0"},
	}, deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !res.NotModified {
		t.Errorf("empty result not reported NotModified: %+v", res)
	}
}
