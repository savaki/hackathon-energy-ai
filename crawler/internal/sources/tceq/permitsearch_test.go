package tceq_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
	"github.com/matt/energy-crawler/internal/sources/tceq"
)

func TestBuildQueryJSON_statewideModeSerialisesLiteralNulls(t *testing.T) {
	t.Parallel()
	b, err := tceq.BuildQueryJSON(tceq.PermitSearchConfig{}, 0)
	if err != nil {
		t.Fatalf("BuildQueryJSON: %v", err)
	}
	got := string(b)

	// Statewide mode is radius/latitude/longitude all null. Omitting the keys
	// is NOT equivalent — it returns a geographically empty result instead of
	// the whole state — so the literal nulls are asserted on the wire bytes.
	for _, want := range []string{`"radius":null`, `"latitude":null`, `"longitude":null`} {
		if !strings.Contains(got, want) {
			t.Errorf("query JSON is missing %s\ngot: %s", want, got)
		}
	}
	for _, unwanted := range []string{`"radius":0`, `"latitude":0`, `"longitude":0`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("query JSON contains %s; a zero coordinate is not statewide mode", unwanted)
		}
	}

	var q map[string]any
	if err := json.Unmarshal(b, &q); err != nil {
		t.Fatalf("query is not valid JSON: %v", err)
	}
	for _, k := range []string{"radius", "latitude", "longitude"} {
		v, ok := q[k]
		if !ok {
			t.Errorf("key %q absent; it must be present and null", k)
		}
		if v != nil {
			t.Errorf("%s = %v, want null", k, v)
		}
	}
}

func TestBuildQueryJSON_filtersAndPagination(t *testing.T) {
	t.Parallel()
	b, err := tceq.BuildQueryJSON(tceq.PermitSearchConfig{PageSize: 200}, 3)
	if err != nil {
		t.Fatalf("BuildQueryJSON: %v", err)
	}
	var q struct {
		PermitStatus  []string `json:"permitStatus"`
		MediaPrograms []struct {
			MediaCd     string   `json:"mediaCd"`
			ProgramDesc []string `json:"programDesc"`
		} `json:"mediaPrograms"`
		Pageable struct {
			Paged      bool `json:"paged"`
			PageNumber int  `json:"pageNumber"`
			PageSize   int  `json:"pageSize"`
		} `json:"pageable"`
	}
	if err := json.Unmarshal(b, &q); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(q.PermitStatus) != 1 || q.PermitStatus[0] != "NEW APPLICATION" {
		t.Errorf("permitStatus = %v, want [NEW APPLICATION]", q.PermitStatus)
	}
	if len(q.MediaPrograms) != 1 || q.MediaPrograms[0].MediaCd != "AIR" {
		t.Errorf("mediaPrograms = %+v, want one AIR entry", q.MediaPrograms)
	}
	if len(q.MediaPrograms[0].ProgramDesc) != 1 || q.MediaPrograms[0].ProgramDesc[0] != "Air New Source" {
		t.Errorf("programDesc = %v, want [Air New Source]", q.MediaPrograms[0].ProgramDesc)
	}
	if !q.Pageable.Paged || q.Pageable.PageNumber != 3 || q.Pageable.PageSize != 200 {
		t.Errorf("pageable = %+v, want paged page 3 size 200", q.Pageable)
	}
}

func TestPermitSearchConfig_pageSizeIsClamped(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   int
		want int
	}{
		{"zero uses the default", 0, 200},
		{"negative uses the default", -5, 200},
		{"in range is kept", 50, 50},
		{"above the max is clamped", 5000, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tceq.NewPermitSearch(tceq.PermitSearchConfig{PageSize: tt.in}).Config().PageSize
			if got != tt.want {
				t.Errorf("PageSize = %d, want %d", got, tt.want)
			}
		})
	}
}

// psServer is a fake Permit Search API that enforces the real header contract.
type psServer struct {
	*httptest.Server
	mu sync.Mutex
	// pages maps page number to response body.
	pages map[int][]byte
	// validToken is the only Authorization value accepted; empty accepts any.
	validToken string
	// rejectNext, when > 0, makes that many search calls fail with 403 first.
	rejectNext atomic.Int32
	// searches counts accepted searches.
	searches atomic.Int64
	// lastAuth and lastAppName record the last request's headers.
	lastAuth, lastAppName string
	// tokensIssued counts token fetches.
	tokensIssued atomic.Int64
	// currentToken is what the token endpoint hands out.
	currentToken string
}

func newPSServer(t *testing.T, pages map[int][]byte) *psServer {
	t.Helper()
	s := &psServer{pages: pages, currentToken: makeJWT(testTime.Add(24 * time.Hour))}
	mux := http.NewServeMux()

	mux.HandleFunc("/psp-webservices/v1/token", func(w http.ResponseWriter, _ *http.Request) {
		s.tokensIssued.Add(1)
		s.mu.Lock()
		tok := s.currentToken
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/plain;charset=UTF-8")
		_, _ = w.Write([]byte(tok))
	})

	mux.HandleFunc("/psp-webservices/v1/search/permitsWithPages", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.lastAuth = r.Header.Get("Authorization")
		s.lastAppName = r.Header.Get("AppName")
		s.mu.Unlock()

		// The real API's contract, reproduced exactly.
		if r.Header.Get("AppName") == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"type":"about:blank","title":"Bad Request","status":400,` +
				`"detail":"Required header 'AppName' is not present.",` +
				`"instance":"/psp-webservices/v1/search/permitsWithPages"}`))
			return
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			// A bare token gets 403 with an empty body, as verified live.
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if s.rejectNext.Load() > 0 {
			s.rejectNext.Add(-1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		s.mu.Lock()
		want := s.validToken
		s.mu.Unlock()
		if want != "" && strings.TrimPrefix(auth, "Bearer ") != want {
			w.WriteHeader(http.StatusForbidden)
			return
		}

		var q struct {
			Pageable struct {
				PageNumber int `json:"pageNumber"`
			} `json:"pageable"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		s.mu.Lock()
		body, ok := s.pages[q.Pageable.PageNumber]
		s.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		s.searches.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})

	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// crawler returns a PermitSearchCrawler pointed at this server.
func (s *psServer) crawler(t *testing.T, clk *fixedClock, cfg tceq.PermitSearchConfig) *tceq.PermitSearchCrawler {
	t.Helper()
	cfg.URL = s.URL + "/psp-webservices/v1/search/permitsWithPages"
	c := tceq.NewPermitSearch(cfg)
	httpc := fetch.New(fetch.Config{
		DisableRobots: true, Clock: clk, MaxAttempts: 1,
		DefaultRate: fetch.HostRate{RequestsPerSecond: 1000, Burst: 1000},
	})
	c.SetTokenSource(tceq.NewTokenSource(httpc, clk, tceq.TokenConfig{
		URL: s.URL + "/psp-webservices/v1/token",
	}))
	return c
}

// psDeps builds deps sharing the same HTTP client and clock as the crawler's
// token source.
func psDeps(t *testing.T, clk *fixedClock, store *memStore, log core.Logger) core.Deps {
	t.Helper()
	if store == nil {
		store = newMemStore()
	}
	if log == nil {
		log = &capturingLogger{}
	}
	return core.Deps{
		HTTP: fetch.New(fetch.Config{
			DisableRobots: true, Clock: clk, MaxAttempts: 1,
			DefaultRate: fetch.HostRate{RequestsPerSecond: 1000, Burst: 1000},
		}),
		Store: store, Clock: clk, Log: log,
	}
}

func TestPermitSearch_sendsBearerPrefixAndAppNameHeader(t *testing.T) {
	t.Parallel()
	srv := newPSServer(t, map[int][]byte{0: readFixture(t, "permitsearch_page1_last.json")})
	clk := newClock(testTime)
	c := srv.crawler(t, clk, tceq.PermitSearchConfig{})

	_, err := c.Handle(context.Background(), core.Job{
		Source: tceq.PermitSearchName, Kind: core.KindFetch,
		Params: map[string]string{tceq.ParamPage: "0"},
	}, psDeps(t, clk, nil, nil))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}

	srv.mu.Lock()
	auth, appName := srv.lastAuth, srv.lastAppName
	srv.mu.Unlock()

	// Both are mandatory: without "Bearer " the API returns 403 with an empty
	// body, and without AppName it returns 400.
	if !strings.HasPrefix(auth, "Bearer ") {
		t.Errorf("Authorization = %q, want a %q prefix", auth, "Bearer ")
	}
	if strings.TrimPrefix(auth, "Bearer ") == "" {
		t.Error("Authorization carries the prefix but no token")
	}
	if appName != "psp-frontend" {
		t.Errorf("AppName = %q, want psp-frontend", appName)
	}
}

func TestPermitSearch_missingAppNameHeaderIs400(t *testing.T) {
	t.Parallel()
	// Documents the contract the fake enforces, so a future change to the
	// header code fails loudly rather than silently returning 400 in production.
	srv := newPSServer(t, map[int][]byte{0: readFixture(t, "permitsearch_page0.json")})
	clk := newClock(testTime)
	httpc := fetch.New(fetch.Config{DisableRobots: true, Clock: clk, MaxAttempts: 1,
		DefaultRate: fetch.HostRate{RequestsPerSecond: 1000, Burst: 1000}})

	resp, err := httpc.Do(context.Background(), core.Request{
		Method:  "POST",
		URL:     srv.URL + "/psp-webservices/v1/search/permitsWithPages",
		Headers: map[string]string{"Content-Type": "application/json", "Authorization": "Bearer x"},
		Body:    []byte(`{}`),
	})
	if err == nil {
		t.Fatal("want an error for a request with no AppName header")
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
	if !strings.Contains(string(resp.Body), "Required header 'AppName' is not present.") {
		t.Errorf("body = %s", resp.Body)
	}
}

func TestPermitSearch_tokenExpiryMidRunIsRetriedOnce(t *testing.T) {
	t.Parallel()
	srv := newPSServer(t, map[int][]byte{0: readFixture(t, "permitsearch_page1_last.json")})
	clk := newClock(testTime)
	c := srv.crawler(t, clk, tceq.PermitSearchConfig{})
	deps := psDeps(t, clk, nil, nil)

	// Warm the token cache with a successful page.
	if _, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch, Params: map[string]string{tceq.ParamPage: "0"},
	}, deps); err != nil {
		t.Fatalf("warm-up Handle: %v", err)
	}
	if got := srv.tokensIssued.Load(); got != 1 {
		t.Fatalf("tokens issued = %d, want 1", got)
	}

	// Now the server revokes the token early: the next search 403s once.
	srv.rejectNext.Store(1)
	res, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch, Params: map[string]string{tceq.ParamPage: "0"},
	}, deps)
	if err != nil {
		t.Fatalf("Handle after mid-run expiry: %v", err)
	}
	if res.RecordCount != 0 && len(res.ArtifactKeys) == 0 {
		t.Error("no artifact was stored after the retry")
	}
	// A fresh token must have been fetched and the same page retried.
	if got := srv.tokensIssued.Load(); got != 2 {
		t.Errorf("tokens issued = %d, want 2 (the 403 must trigger exactly one refresh)", got)
	}
	if got := srv.searches.Load(); got != 2 {
		t.Errorf("successful searches = %d, want 2", got)
	}
}

func TestPermitSearch_persistentAuthFailureIsNotRetriedForever(t *testing.T) {
	t.Parallel()
	srv := newPSServer(t, map[int][]byte{0: readFixture(t, "permitsearch_page0.json")})
	clk := newClock(testTime)
	c := srv.crawler(t, clk, tceq.PermitSearchConfig{})

	srv.rejectNext.Store(100) // every attempt fails
	_, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch, Params: map[string]string{tceq.ParamPage: "0"},
	}, psDeps(t, clk, nil, nil))
	if err == nil {
		t.Fatal("want an error when auth keeps failing")
	}
	// Exactly two attempts: the original and one post-refresh retry.
	if got := srv.tokensIssued.Load(); got != 2 {
		t.Errorf("tokens issued = %d, want 2 — a second failure must not loop", got)
	}
}

func TestPermitSearch_paginationEnqueuesNextPageUntilLast(t *testing.T) {
	t.Parallel()
	page0 := readFixture(t, "permitsearch_page0.json")      // last=false, totalPages=2
	page1 := readFixture(t, "permitsearch_page1_last.json") // last=true
	srv := newPSServer(t, map[int][]byte{0: page0, 1: page1})
	clk := newClock(testTime)
	c := srv.crawler(t, clk, tceq.PermitSearchConfig{})
	deps := psDeps(t, clk, nil, nil)

	res0, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch, Params: map[string]string{tceq.ParamPage: "0"},
	}, deps)
	if err != nil {
		t.Fatalf("page 0: %v", err)
	}
	var nextFetch, nextParse int
	for _, j := range res0.NextJobs {
		switch j.Kind {
		case core.KindFetch:
			nextFetch++
			if j.Params[tceq.ParamPage] != "1" {
				t.Errorf("next fetch page = %q, want 1", j.Params[tceq.ParamPage])
			}
		case core.KindParse:
			nextParse++
		}
	}
	if nextFetch != 1 || nextParse != 1 {
		t.Errorf("page 0 NextJobs: %d fetch, %d parse; want 1 and 1", nextFetch, nextParse)
	}

	res1, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch, Params: map[string]string{tceq.ParamPage: "1"},
	}, deps)
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	for _, j := range res1.NextJobs {
		if j.Kind == core.KindFetch {
			t.Errorf("last page still enqueued a fetch for page %q", j.Params[tceq.ParamPage])
		}
	}
}

func TestPermitSearch_paginationStopsWhenPageCountIsExhausted(t *testing.T) {
	t.Parallel()
	// last=false but number+1 >= totalPages: the crawler must still stop.
	// Trusting a single signal is how a paginator loops forever.
	body := []byte(`{"totalElements":1,"totalPages":1,"size":200,"number":0,` +
		`"numberOfElements":1,"first":true,"last":false,"empty":false,"content":[` +
		string(oneRecord(t)) + `]}`)
	srv := newPSServer(t, map[int][]byte{0: body})
	clk := newClock(testTime)
	c := srv.crawler(t, clk, tceq.PermitSearchConfig{})

	res, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch, Params: map[string]string{tceq.ParamPage: "0"},
	}, psDeps(t, clk, nil, nil))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	for _, j := range res.NextJobs {
		if j.Kind == core.KindFetch {
			t.Error("enqueued another fetch despite number+1 >= totalPages")
		}
	}
}

func TestDecodePermitSearch_stringPaddingIsStripped(t *testing.T) {
	t.Parallel()
	recs, _, err := tceq.DecodePermitSearch(readFixture(t, "permitsearch_page0.json"))
	if err != nil {
		t.Fatalf("DecodePermitSearch: %v", err)
	}
	if len(recs) == 0 {
		t.Fatal("no records decoded")
	}
	for _, r := range recs {
		// The API pads values inside the JSON: "AIR  ", "ACTIVE    ".
		if r.MediaCode != "AIR" {
			t.Errorf("MediaCode = %q, want %q — padding must be stripped on decode", r.MediaCode, "AIR")
		}
		for name, v := range map[string]string{
			"RegNumber": r.RegNumber, "Location": r.Location, "City": r.City,
			"Zip": r.Zip, "StatusCode": r.StatusCode, "County": r.County,
		} {
			if v != strings.TrimSpace(v) {
				t.Errorf("%s = %q retains padding", name, v)
			}
		}
	}
}

func TestDecodePermitSearch_coreFieldsAreCarried(t *testing.T) {
	t.Parallel()
	recs, info, err := tceq.DecodePermitSearch(readFixture(t, "permitsearch_page0.json"))
	if err != nil {
		t.Fatalf("DecodePermitSearch: %v", err)
	}
	if info.TotalElements != 2230 {
		t.Errorf("TotalElements = %d, want 2230", info.TotalElements)
	}
	var abi *tceq.PermitSearchRecord
	for i := range recs {
		if recs[i].IDNumber == "PSDTX1692" {
			abi = &recs[i]
		}
	}
	if abi == nil {
		t.Fatal("the PSDTX1692 fixture row was not decoded")
	}
	tests := []struct{ name, got, want string }{
		{"RegNumber", abi.RegNumber, "RN112247101"},
		{"IssueToName", abi.IssueToName, "Voltagrid LLC"},
		{"StatusCode", abi.StatusCode, "NEW APPLICATION"},
		{"IDTypeName", abi.IDTypeName, "PERMIT"},
		{"NaicsCode", abi.NaicsCode, "221112"},
		{"County", abi.County, "SHACKELFORD"},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s = %q, want %q", tt.name, tt.got, tt.want)
		}
	}
	// The whole reason this endpoint exists.
	if !abi.HasCoordinates() {
		t.Error("record has no coordinates; geocoding is the point of this feed")
	}
	if abi.Latitude == 0 || abi.Longitude == 0 {
		t.Errorf("lat/long = %v,%v", abi.Latitude, abi.Longitude)
	}
	if abi.AddnID == 0 {
		t.Error("AddnID is zero; it is the unique row key")
	}
}

func TestDecodePermitSearch_affiliationDateIsNotTheApplicationDate(t *testing.T) {
	t.Parallel()
	recs, _, err := tceq.DecodePermitSearch(readFixture(t, "permitsearch_page0.json"))
	if err != nil {
		t.Fatalf("DecodePermitSearch: %v", err)
	}
	var withDate int
	for _, r := range recs {
		if !r.AffiliationBeginDate.IsZero() {
			withDate++
			// "2025-12-16T00:00:00.000" carries no zone; parsing it as UTC
			// would shift the calendar date. It must be a Chicago wall clock.
			if h := r.AffiliationBeginDate.UTC().Hour(); h != 5 && h != 6 {
				t.Errorf("AffiliationBeginDate %v does not look like a Chicago midnight", r.AffiliationBeginDate)
			}
		}
	}
	if withDate == 0 {
		t.Error("no record carried an affiliation date")
	}
}

func TestDecodePermitSearch_opCnFieldsAreNullInLiveData(t *testing.T) {
	t.Parallel()
	// Documents the live finding rather than asserting a wish: opCnNumber was
	// null on every record sampled, so the CN join leg cannot work today.
	recs, _, err := tceq.DecodePermitSearch(readFixture(t, "permitsearch_page0.json"))
	if err != nil {
		t.Fatalf("DecodePermitSearch: %v", err)
	}
	for _, r := range recs {
		if r.OpCnNumber != "" {
			t.Errorf("addnId %d has opCnNumber %q — the live fixture had none; "+
				"if TCEQ has populated it, revisit the CN join leg", r.AddnID, r.OpCnNumber)
		}
	}
}

func TestDecodePermitSearch_schemaDriftOnAbsentField(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"reRegNumber", "aiLatDecCoord", "addnId", "opCnNumber"} {
		t.Run("missing "+missing, func(t *testing.T) {
			body := stripField(t, readFixture(t, "permitsearch_page0.json"), missing)
			_, _, err := tceq.DecodePermitSearch(body)
			if !errors.Is(err, tceq.ErrSchemaDrift) {
				t.Fatalf("err = %v, want ErrSchemaDrift", err)
			}
			var d *tceq.SchemaDriftError
			if !errors.As(err, &d) {
				t.Fatalf("err is not a *SchemaDriftError: %v", err)
			}
			if len(d.Missing) != 1 || d.Missing[0] != missing {
				t.Errorf("Missing = %v, want [%s]", d.Missing, missing)
			}
		})
	}
}

func TestDecodePermitSearch_nullFieldIsDataNotDrift(t *testing.T) {
	t.Parallel()
	// The distinction that matters: a key present with a null value is data
	// (opCnNumber is null on every live record). A key that is GONE is drift.
	body := []byte(`{"totalElements":1,"totalPages":1,"size":1,"number":0,"numberOfElements":1,
	 "first":true,"last":true,"empty":false,"content":[` + string(oneRecord(t)) + `]}`)
	recs, _, err := tceq.DecodePermitSearch(body)
	if err != nil {
		t.Fatalf("a record with null opCnNumber must decode, got: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("decoded %d records, want 1", len(recs))
	}
	if recs[0].OpCnNumber != "" {
		t.Errorf("OpCnNumber = %q, want empty for a JSON null", recs[0].OpCnNumber)
	}
}

func TestParsePermitSearch_recordIDsAreDistinctPerAddnID(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	if _, err := tceq.ParsePermitSearch(context.Background(), readFixture(t, "permitsearch_page0.json"),
		tceq.PermitSearchParseOptions{
			Store: store, SourceURL: "https://permit-search.tceq.texas.gov/x", FetchedAt: testTime,
		}); err != nil {
		t.Fatalf("ParsePermitSearch: %v", err)
	}
	envs := store.recordsUnder(t, "records/tceq/permit_search/")

	// Three fixture rows share RN112247101. reRegNumber is NOT unique; addnId
	// is. Keying on the RN would silently collapse three authorisations to one.
	byID := map[string]bool{}
	var sharedRN int
	for _, e := range envs {
		var r tceq.PermitSearchRecord
		remarshal(t, e.Payload, &r)
		if r.RegNumber == "RN112247101" {
			sharedRN++
		}
		if byID[e.RecordID] {
			t.Errorf("duplicate RecordID %s", e.RecordID)
		}
		byID[e.RecordID] = true
	}
	if sharedRN != 3 {
		t.Errorf("%d rows share RN112247101, want 3", sharedRN)
	}
	if len(byID) != len(envs) {
		t.Errorf("%d distinct RecordIDs for %d records", len(byID), len(envs))
	}
}

func TestParsePermitSearch_idempotent(t *testing.T) {
	t.Parallel()
	run := func() []string {
		store := newMemStore()
		if _, err := tceq.ParsePermitSearch(context.Background(), readFixture(t, "permitsearch_page0.json"),
			tceq.PermitSearchParseOptions{
				Store: store, SourceURL: "https://permit-search.tceq.texas.gov/x",
				ArtifactKey: "raw/tceq/permit_search/2026/08/06/aaa-p0.json", FetchedAt: testTime,
			}); err != nil {
			t.Fatalf("ParsePermitSearch: %v", err)
		}
		var ids []string
		for _, e := range store.recordsUnder(t, "records/tceq/permit_search/") {
			ids = append(ids, e.RecordID)
		}
		return ids
	}
	a, b := run(), run()
	if len(a) == 0 {
		t.Fatal("no records")
	}
	for i := range a {
		if a[i] != b[i] {
			t.Errorf("RecordID[%d] not reproducible: %s vs %s", i, a[i], b[i])
		}
	}
}

func TestParsePermitSearch_warnsWhenOpCnCoverageIsZero(t *testing.T) {
	t.Parallel()
	log := &capturingLogger{}
	res, err := tceq.ParsePermitSearch(context.Background(), readFixture(t, "permitsearch_page0.json"),
		tceq.PermitSearchParseOptions{
			Store: newMemStore(), Log: log,
			SourceURL: "https://permit-search.tceq.texas.gov/x", FetchedAt: testTime,
		})
	if err != nil {
		t.Fatalf("ParsePermitSearch: %v", err)
	}
	if !log.contains("opCnNumber empty on every record") {
		t.Error("zero opCnNumber coverage was not warned about")
	}
	if !strings.Contains(res.Notes, "with opCnNumber") {
		t.Errorf("Notes does not report opCn coverage: %q", res.Notes)
	}
	if !strings.Contains(res.Notes, "with coordinates") {
		t.Errorf("Notes does not report coordinate coverage: %q", res.Notes)
	}
}

func TestPermitSearch_nameSeedsAndRobots(t *testing.T) {
	t.Parallel()
	c := tceq.NewPermitSearch(tceq.PermitSearchConfig{})
	if c.Name() != "tceq.permitsearch" {
		t.Errorf("Name() = %q", c.Name())
	}
	// Unlike the NSR host, this one permits crawling.
	if c.RobotsRestricted() {
		t.Error("RobotsRestricted() = true; permit-search.tceq.texas.gov allows crawling")
	}
	if seeds := c.Seeds(); len(seeds) != 1 || seeds[0].Kind != core.KindDiscover {
		t.Errorf("Seeds() = %+v", seeds)
	}
}

func TestPermitSearch_roundTripFetchThenParse(t *testing.T) {
	t.Parallel()
	srv := newPSServer(t, map[int][]byte{0: readFixture(t, "permitsearch_page1_last.json")})
	clk := newClock(testTime)
	store := newMemStore()
	c := srv.crawler(t, clk, tceq.PermitSearchConfig{})
	deps := psDeps(t, clk, store, nil)

	fetchRes, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch, Params: map[string]string{tceq.ParamPage: "0"},
	}, deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	var parseJob core.Job
	for _, j := range fetchRes.NextJobs {
		if j.Kind == core.KindParse {
			parseJob = j
		}
	}
	if parseJob.Kind == "" {
		t.Fatal("no parse job was enqueued")
	}

	// The parse job must be self-sufficient: provenance travels in the job
	// params and the artifact metadata, so it survives a queue round trip.
	parseRes, err := c.Handle(context.Background(), parseJob, deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parseRes.RecordCount == 0 {
		t.Error("parse emitted no records")
	}
	for _, e := range store.recordsUnder(t, "records/tceq/permit_search/") {
		if e.SourceURL == "" || e.FetchedAt.IsZero() || e.ArtifactKey == "" {
			t.Errorf("envelope lost provenance across the queue boundary: %+v", e)
		}
	}
}

func TestPermitSearch_parseJobWithoutArtifactKey(t *testing.T) {
	t.Parallel()
	c := tceq.NewPermitSearch(tceq.PermitSearchConfig{})
	_, err := c.Handle(context.Background(), core.Job{Kind: core.KindParse}, psDeps(t, newClock(testTime), nil, nil))
	if err == nil || !strings.Contains(err.Error(), tceq.ParamArtifactKey) {
		t.Errorf("err = %v, want a missing-artifact-key error", err)
	}
}

func TestPermitSearch_discoverEnqueuesFirstPage(t *testing.T) {
	t.Parallel()
	c := tceq.NewPermitSearch(tceq.PermitSearchConfig{})
	res, err := c.Handle(context.Background(), core.Job{Kind: core.KindDiscover},
		psDeps(t, newClock(testTime), nil, nil))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(res.NextJobs) != 1 || res.NextJobs[0].Params[tceq.ParamPage] != "0" {
		t.Errorf("NextJobs = %+v, want one fetch of page 0", res.NextJobs)
	}
}

// oneRecord returns a single minimal record with every required field present
// and opCnNumber explicitly null.
func oneRecord(t *testing.T) []byte {
	t.Helper()
	var page struct {
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(readFixture(t, "permitsearch_page0.json"), &page); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	if len(page.Content) == 0 {
		t.Fatal("fixture has no content")
	}
	return page.Content[0]
}

// stripField removes a key from every record in a page fixture.
func stripField(t *testing.T, body []byte, key string) []byte {
	t.Helper()
	var page map[string]any
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	content, _ := page["content"].([]any)
	for _, r := range content {
		if m, ok := r.(map[string]any); ok {
			delete(m, key)
		}
	}
	out, err := json.Marshal(page)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return out
}

var _ = fmt.Sprint
var _ = atomic.Int64{}

// TestParsePermitSearch_pagesOfOneQueryDoNotOverwriteEachOther is the
// source-level regression test for the part-key collision that lost 2,200 of
// 2,232 records on a live run.
//
// The permit search paginates, and every page is fetched and parsed as its own
// job, so all of a query's pages land in one (source, dataset, dt=) partition.
// The batch writer's part counter is per-writer and starts at zero, so before
// ParsePermitSearch passed a discriminator every page wrote part-0000 and the
// last page to finish erased all the others.
//
// This asserts on the object store. It deliberately does not assert on the
// returned Result: each page's Result described only its own work and reported
// success, which is exactly why the loss went unnoticed.
func TestParsePermitSearch_pagesOfOneQueryDoNotOverwriteEachOther(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newMemStore()

	pages := []struct{ artifactKey, fixture string }{
		{"raw/tceq/permit_search/2026/08/06/aaa111-page-0000.json", "permitsearch_page0.json"},
		{"raw/tceq/permit_search/2026/08/06/bbb222-page-0001.json", "permitsearch_page1_last.json"},
	}
	perPage := make([]int, len(pages))
	for i, p := range pages {
		res, err := tceq.ParsePermitSearch(ctx, readFixture(t, p.fixture), tceq.PermitSearchParseOptions{
			Store:       store,
			SourceURL:   "https://permit-search.tceq.texas.gov/api/permitSearch",
			ArtifactKey: p.artifactKey,
			FetchedAt:   testTime,
		})
		if err != nil {
			t.Fatalf("ParsePermitSearch(%s): %v", p.fixture, err)
		}
		perPage[i] = res.RecordCount
		if perPage[i] == 0 {
			t.Fatalf("%s emitted no records; the fixture cannot prove anything", p.fixture)
		}
	}

	prefix := "records/tceq/" + tceq.PermitSearchDataset + "/"
	keys, err := store.List(ctx, prefix)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(keys) != len(pages) {
		t.Fatalf("store holds %d objects under %s (%v), want %d — one page overwrote another",
			len(keys), prefix, keys, len(pages))
	}

	// Both pages' records must survive, not just both objects.
	want := perPage[0] + perPage[1]
	if got := len(store.recordsUnder(t, prefix)); got != want {
		t.Errorf("%d records survived, want %d (%d from page 0 + %d from page 1)",
			got, want, perPage[0], perPage[1])
	}
}
