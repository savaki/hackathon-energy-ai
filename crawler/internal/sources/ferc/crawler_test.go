package ferc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
	"github.com/matt/energy-crawler/internal/sources/ferc"
)

var (
	fercFetchedAt = time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	fercNow       = time.Date(2026, 8, 6, 9, 0, 0, 0, time.UTC)
)

func fercEnvelopes(t *testing.T, store *memStore) []core.Envelope {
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

func TestDiscover_resolvesDatasetsAtRuntimeAndEnqueuesFetches(t *testing.T) {
	t.Parallel()
	deps, _, http, log := newDeps(fercNow)
	c := ferc.New(ferc.Config{APIKey: "TESTKEY"})
	http.responses[ferc.DefaultCatalogURL] = &core.Response{
		StatusCode: 200,
		Body:       readFixture(t, catalogHTML),
		FetchedAt:  fercFetchedAt,
	}

	res, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindDiscover,
		Params: map[string]string{ferc.ParamTarget: ferc.TargetDatasets},
	}, deps)
	if err != nil {
		t.Fatalf("discover error = %v", err)
	}
	if len(res.NextJobs) != 6 {
		t.Fatalf("enqueued %d fetches, want one per dataset spec", len(res.NextJobs))
	}
	seen := map[string]bool{}
	for _, j := range res.NextJobs {
		if j.Kind != core.KindFetch || j.ID == "" {
			t.Errorf("bad job %+v", j)
		}
		key := j.Params[ferc.ParamDataset]
		seen[key] = true
		if j.Params[ferc.ParamDatasetID] == "" {
			t.Errorf("dataset %s carries no resolved id for provenance", key)
		}
		if j.Params[ferc.ParamURL] == "" || strings.Contains(j.Params[ferc.ParamURL], "TESTKEY") {
			t.Errorf("dataset %s has a missing URL or leaked key: %q", key, j.Params[ferc.ParamURL])
		}
	}
	for _, spec := range ferc.DatasetSpecs() {
		if !seen[spec.Key] {
			t.Errorf("no fetch enqueued for %s", spec.Key)
		}
	}
	if !log.contains("resolved dataset") {
		t.Error("the resolved dataset identifiers were not logged")
	}
}

func TestDiscover_failsLoudlyWhenADatasetDisappears(t *testing.T) {
	t.Parallel()
	deps, _, http, _ := newDeps(fercNow)
	c := ferc.New(ferc.Config{APIKey: "K"})
	// A catalog that no longer lists the Form 556 asset at all.
	http.responses[ferc.DefaultCatalogURL] = &core.Response{
		StatusCode: 200,
		Body: []byte(`<script id="__NEXT_DATA__" type="application/json">` +
			`{"props":{"pageProps":{"datasets":[{"asset_title":"Market-Based Rate Database",` +
			`"dataset_title":"Entities to Entities","pfdp_asset_id":1,"pfdp_dataset_id":14,` +
			`"pfdp_url":"market-based-rate-database/entities-to-entities"}]}}}</script>`),
		FetchedAt: fercFetchedAt,
	}
	_, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindDiscover,
		Params: map[string]string{ferc.ParamTarget: ferc.TargetDatasets},
	}, deps)
	if !errors.Is(err, ferc.ErrDatasetNotFound) {
		t.Fatalf("error = %v, want one wrapping ErrDatasetNotFound", err)
	}
	// A vanished dataset must not be silently skipped: that is how a crawl
	// quietly stops producing the ownership graph.
	if !strings.Contains(err.Error(), "Direct Ownership") {
		t.Errorf("error does not name the missing dataset: %v", err)
	}
}

func TestDiscover_worksWithoutAnAPIKeyButFetchDoesNot(t *testing.T) {
	t.Parallel()
	deps, _, http, _ := newDeps(fercNow)
	c := ferc.New(ferc.Config{}) // no key
	http.responses[ferc.DefaultCatalogURL] = &core.Response{
		StatusCode: 200, Body: readFixture(t, catalogHTML), FetchedAt: fercFetchedAt,
	}

	// The catalog is open, so discovery still resolves identifiers.
	res, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindDiscover,
		Params: map[string]string{ferc.ParamTarget: ferc.TargetDatasets},
	}, deps)
	if err != nil {
		t.Fatalf("discovery must work without a key: %v", err)
	}
	if len(res.NextJobs) == 0 {
		t.Fatal("no jobs enqueued")
	}
	for _, j := range res.NextJobs {
		if j.Params[ferc.ParamURL] != "" {
			t.Errorf("a job carries a URL with no key configured: %q", j.Params[ferc.ParamURL])
		}
	}

	// The fetch is where it must fail, with an actionable message.
	_, err = c.Handle(context.Background(), res.NextJobs[0], deps)
	if !errors.Is(err, ferc.ErrAPIKeyRequired) {
		t.Fatalf("error = %v, want one wrapping ErrAPIKeyRequired", err)
	}
	if !strings.Contains(err.Error(), ferc.APIKeySignupURL) {
		t.Errorf("the error must say how to obtain a key: %v", err)
	}
}

func TestFetch_treatsA403AsAKeyProblemNotAParseProblem(t *testing.T) {
	t.Parallel()
	deps, _, http, _ := newDeps(fercNow)
	c := ferc.New(ferc.Config{APIKey: "BADKEY"})
	u := "https://api.data.ferc.gov/v1/dataset/37/download?api_key=BADKEY"
	http.responses[u] = &core.Response{
		StatusCode: 403,
		Body:       []byte(`{"error":{"code":"API_KEY_INVALID"}}`),
		FetchedAt:  fercFetchedAt,
	}
	_, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch,
		Params: map[string]string{
			ferc.ParamDataset: ferc.SpecForm556Upstream.Key,
			ferc.ParamURL:     u,
		},
	}, deps)
	if !errors.Is(err, ferc.ErrAPIKeyRequired) {
		t.Fatalf("error = %v, want one wrapping ErrAPIKeyRequired", err)
	}
	if strings.Contains(err.Error(), "BADKEY") {
		t.Errorf("the API key leaked into an error message: %v", err)
	}
}

// TestAPIKeyIsRedactedEverywhereItCouldLeak: the key is a credential, and
// SourceURL ships downstream as the provenance the product claim rests on.
func TestAPIKeyIsRedactedEverywhereItCouldLeak(t *testing.T) {
	t.Parallel()
	deps, store, http, _ := newDeps(fercNow)
	c := ferc.New(ferc.Config{APIKey: "SUPERSECRET"})
	u := "https://api.data.ferc.gov/v1/dataset/36/download?api_key=SUPERSECRET"
	http.responses[u] = &core.Response{
		StatusCode: 200,
		Body:       readFixture(t, "form556_direct_ownership.csv"),
		FetchedAt:  fercFetchedAt,
	}

	res, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch,
		Params: map[string]string{
			ferc.ParamDataset: ferc.SpecForm556Direct.Key,
			ferc.ParamURL:     u,
		},
	}, deps)
	if err != nil {
		t.Fatalf("fetch error = %v", err)
	}
	meta, err := store.Meta(context.Background(), res.ArtifactKeys[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(meta["source_url"], "SUPERSECRET") {
		t.Errorf("the key reached artifact metadata: %q", meta["source_url"])
	}
	if !strings.Contains(meta["source_url"], "api_key=REDACTED") {
		t.Errorf("source_url = %q, want the key redacted in place", meta["source_url"])
	}

	// And into the records.
	parseJob := res.NextJobs[0]
	if _, err := c.Handle(context.Background(), parseJob, deps); err != nil {
		t.Fatalf("parse error = %v", err)
	}
	for _, e := range fercEnvelopes(t, store) {
		if strings.Contains(e.SourceURL, "SUPERSECRET") {
			t.Fatalf("the key reached a record's SourceURL: %q", e.SourceURL)
		}
	}

	// A key rotation must not change every job identity.
	a := ferc.JobID(core.KindFetch, map[string]string{ferc.ParamURL: "https://x/y?api_key=AAA"})
	b := ferc.JobID(core.KindFetch, map[string]string{ferc.ParamURL: "https://x/y?api_key=BBB"})
	if a != b {
		t.Error("rotating the API key changed the job ID")
	}
}

func TestParse_emitsOwnershipEdgeRecordsWithProvenance(t *testing.T) {
	t.Parallel()
	deps, store, _, _ := newDeps(fercNow)
	c := ferc.New(ferc.Config{})
	res, err := c.ParseDatasetBytes(context.Background(), ferc.ParseInput{
		Body:        readFixture(t, "form556_upstream_ownership.csv"),
		DatasetKey:  ferc.SpecForm556Upstream.Key,
		SourceURL:   "https://api.data.ferc.gov/v1/dataset/37/download?api_key=REDACTED",
		ArtifactKey: "raw/ferc/form556_upstream_ownership/2026/08/05/abc123def456-x.csv",
		FetchedAt:   fercFetchedAt,
	}, deps)
	if err != nil {
		t.Fatalf("ParseDatasetBytes error = %v", err)
	}
	if res.RecordCount == 0 {
		t.Fatal("no records emitted")
	}
	envs := fercEnvelopes(t, store)
	for _, e := range envs {
		if e.Dataset != ferc.DatasetOwnershipEdges {
			t.Errorf("dataset = %q, want %q", e.Dataset, ferc.DatasetOwnershipEdges)
		}
		if e.SourceURL == "" || e.FetchedAt.IsZero() || e.ArtifactKey == "" {
			t.Errorf("record %s is missing provenance", e.RecordID)
		}
		p, ok := e.Payload.(map[string]any)
		if !ok {
			t.Fatalf("payload is %T", e.Payload)
		}
		// The regime and its dataset must be on every record.
		if p["regime"] != string(ferc.RegimeForm556) {
			t.Errorf("record %s regime = %v", e.RecordID, p["regime"])
		}
		if p["source_dataset"] != ferc.SpecForm556Upstream.Key {
			t.Errorf("record %s source_dataset = %v", e.RecordID, p["source_dataset"])
		}
		if _, has := p["coverage"]; !has {
			t.Errorf("record %s carries no coverage boundary", e.RecordID)
		}
	}
}

func TestParse_isIdempotentAcrossRuns(t *testing.T) {
	t.Parallel()
	run := func() (core.Result, *memStore) {
		deps, store, _, _ := newDeps(fercNow)
		c := ferc.New(ferc.Config{})
		res, err := c.ParseDatasetBytes(context.Background(), ferc.ParseInput{
			Body:        readFixture(t, "form556_direct_ownership.csv"),
			DatasetKey:  ferc.SpecForm556Direct.Key,
			SourceURL:   "https://example.invalid/x.csv",
			ArtifactKey: "raw/ferc/form556_direct_ownership/2026/08/05/abc-x.csv",
			FetchedAt:   fercFetchedAt,
		}, deps)
		if err != nil {
			t.Fatal(err)
		}
		return res, store
	}
	res1, store1 := run()
	res2, store2 := run()

	if strings.Join(res1.RecordKeys, ",") != strings.Join(res2.RecordKeys, ",") {
		t.Errorf("record keys differ: %v vs %v", res1.RecordKeys, res2.RecordKeys)
	}
	for _, k := range res1.RecordKeys {
		a, _ := store1.get(k)
		b, _ := store2.get(k)
		if !bytes.Equal(a, b) {
			t.Errorf("batch %s is not byte-identical between runs", k)
		}
	}
	seen := map[string]bool{}
	for _, e := range fercEnvelopes(t, store1) {
		if seen[e.RecordID] {
			t.Errorf("duplicate RecordID %s", e.RecordID)
		}
		seen[e.RecordID] = true
	}
	if len(seen) == 0 {
		t.Fatal("no records")
	}
}

func TestFetch_reFetchingAStoredArtifactIsANotModifiedNoOp(t *testing.T) {
	t.Parallel()
	deps, store, http, _ := newDeps(fercNow)
	c := ferc.New(ferc.Config{APIKey: "K"})
	u := "https://api.data.ferc.gov/v1/dataset/26/download?api_key=K"
	http.responses[u] = &core.Response{
		StatusCode: 200, Body: readFixture(t, "cid_listing.csv"), FetchedAt: fercFetchedAt,
	}
	job := core.Job{Kind: core.KindFetch, Params: map[string]string{
		ferc.ParamDataset: ferc.SpecCIDListing.Key, ferc.ParamURL: u,
	}}
	if _, err := c.Handle(context.Background(), job, deps); err != nil {
		t.Fatal(err)
	}
	before := len(store.keys())
	second, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatal(err)
	}
	if !second.NotModified {
		t.Error("a re-fetch of stored bytes must report NotModified")
	}
	if len(store.keys()) != before {
		t.Error("the second fetch wrote a duplicate object")
	}
}

// --- eLibrary -----------------------------------------------------------

func TestELibraryQuery_usesEmptyStringsNotNulls(t *testing.T) {
	t.Parallel()
	// A null in any string field makes the live service answer 200 with
	// {"success":false,"errorMessage":"Object reference not set to an instance of an object."}.
	body, err := json.Marshal(ferc.NewELibraryQuery())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(":null")) {
		t.Errorf("the query body contains a null, which the service rejects: %s", body)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"searchText", "dateSearches", "relativeDateSearches", "categories", "libraries",
		"documentClass", "affiliations", "docketSearches", "fedRegisterCite",
		"fedCourtCaseNumber", "fercCite", "accessionNumber", "opinion", "orderNumber",
		"docketed", "parentAccessionNumber", "eFiling", "availability",
		"resultsPerPage", "curPage", "sortBy", "groupBy", "idolResultID", "allDates",
	} {
		v, present := decoded[required]
		if !present {
			t.Errorf("the query body omits %q", required)
		}
		if v == nil {
			t.Errorf("field %q is null; the service throws on nulls", required)
		}
	}
	// The request field is spelled correctly. The download endpoint is not.
	if _, ok := decoded["accessionNumber"]; !ok {
		t.Error("the request body must use the correctly spelled accessionNumber")
	}
}

func TestELibraryQuery_buildersProduceTheVerifiedShape(t *testing.T) {
	t.Parallel()
	q := ferc.NewELibraryQuery().
		WithFiledBetween(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)).
		WithDocketPrefix("QF26").
		WithPage(2, 25)

	if len(q.DateSearches) != 1 {
		t.Fatalf("DateSearches = %+v", q.DateSearches)
	}
	d := q.DateSearches[0]
	if d.DateType != ferc.ELibraryDateTypeFiled || d.StartDate != "2026-07-01" || d.EndDate != "2026-08-05" {
		t.Errorf("date search = %+v", d)
	}
	if len(q.Categories) != 2 {
		t.Errorf("Categories = %v, want the Issuance/Submittal pair the application sends", q.Categories)
	}
	if len(q.DocketSearches) != 1 || q.DocketSearches[0].DocketNumber != "QF26" {
		t.Errorf("DocketSearches = %+v", q.DocketSearches)
	}
	if q.DocketSearches[0].SubDocketNumbers == nil {
		t.Error("SubDocketNumbers must be an empty slice, not nil")
	}
	if q.CurPage != 2 || q.ResultsPerPage != 25 {
		t.Errorf("paging = %d/%d", q.CurPage, q.ResultsPerPage)
	}
	if ferc.NewELibraryQuery().WithPage(0, 0).CurPage != 1 {
		t.Error("page numbers are 1-based")
	}
}

func TestELibraryHit_decodesTheMisspelledAccessionField(t *testing.T) {
	t.Parallel()
	// The API misspells accession as "acesssionNumber", with three s, in at
	// least one place. Matching only the correct spelling silently yields an
	// empty document identifier.
	cases := []struct{ name, body, want string }{
		{"correct spelling", `{"accessionNumber":"20260805-1234"}`, "20260805-1234"},
		{"misspelled, as the API writes it", `{"acesssionNumber":"20260805-5678"}`, "20260805-5678"},
		{"snake case", `{"accession_number":"20260805-9999"}`, "20260805-9999"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var h ferc.ELibraryHit
			if err := json.Unmarshal([]byte(tc.body), &h); err != nil {
				t.Fatal(err)
			}
			if h.AccessionNumber != tc.want {
				t.Errorf("AccessionNumber = %q, want %q", h.AccessionNumber, tc.want)
			}
			if h.Raw == nil {
				t.Error("Raw must preserve the original hit")
			}
		})
	}

	// The applicant list is comma-delimited in one field.
	var h ferc.ELibraryHit
	if err := json.Unmarshal([]byte(
		`{"DocketFullNumber":"QF26-1234-000","DocketFilingDate":"2026-07-15",`+
			`"CommaDelimitedApplicantsList":"Blue Ridge Solar Holdings, LLC,Meridian Global Holdings Inc."}`), &h); err != nil {
		t.Fatal(err)
	}
	if h.DocketFullNumber != "QF26-1234-000" || h.DocketFilingDate != "2026-07-15" {
		t.Errorf("hit = %+v", h)
	}
	if len(h.Applicants) < 2 {
		t.Errorf("Applicants = %v, want the comma-delimited list split", h.Applicants)
	}
}

func TestELibraryClient_downloadURLKeepsTheServersMisspelling(t *testing.T) {
	t.Parallel()
	c := ferc.NewELibraryClient("", nil)
	got := c.DownloadPDFURL("20260805-1234")
	// Correcting the spelling breaks the request against the live server.
	if !strings.Contains(got, "acesssionNumber=20260805-1234") {
		t.Errorf("DownloadPDFURL = %q, want the server's three-s spelling", got)
	}
	if strings.Contains(got, "?accessionNumber=") {
		t.Error("the misspelling was helpfully corrected; the server will reject that")
	}
}

func TestELibraryClient_reportsANullFieldFailureWithAHint(t *testing.T) {
	t.Parallel()
	deps, _, http, _ := newDeps(fercNow)
	c := ferc.NewELibraryClient("", deps.HTTP)
	http.responses[c.SearchURL()] = &core.Response{
		StatusCode: 200,
		Body: []byte(`{"searchHits":null,"totalHits":0,"numHits":0,"success":false,` +
			`"errorMessage":"Object reference not set to an instance of an object.","searchResultId":null}`),
		FetchedAt: fercFetchedAt,
	}
	_, err := c.Search(context.Background(), ferc.NewELibraryQuery())
	if !errors.Is(err, ferc.ErrELibrarySearchFailed) {
		t.Fatalf("error = %v, want one wrapping ErrELibrarySearchFailed", err)
	}
	// The cause is obscure enough that the error should name it.
	if !strings.Contains(err.Error(), "NewELibraryQuery") {
		t.Errorf("the error does not hint at the null-field cause: %v", err)
	}
}

// TestELibraryClient_zeroHitsWithSuccessIsSurfaced guards the behaviour
// observed live on 2026-08-05: anonymous AdvancedSearch calls returned
// success=true with zero hits for queries the web UI answers with thousands of
// documents. Treating that as a normal empty result would let the docket feed
// report "no new filings" indefinitely.
func TestELibraryClient_zeroHitsWithSuccessIsSurfaced(t *testing.T) {
	t.Parallel()
	deps, _, http, _ := newDeps(fercNow)
	c := ferc.NewELibraryClient("", deps.HTTP)
	http.responses[c.SearchURL()] = &core.Response{
		StatusCode: 200,
		Body:       []byte(`{"searchHits":[],"totalHits":0,"numHits":0,"success":true,"errorMessage":null}`),
		FetchedAt:  fercFetchedAt,
	}
	resp, err := c.Search(context.Background(), ferc.NewELibraryQuery())
	if !errors.Is(err, ferc.ErrELibraryNoResults) {
		t.Fatalf("error = %v, want ErrELibraryNoResults", err)
	}
	if resp == nil {
		t.Fatal("the response must still be returned alongside the sentinel")
	}
	if !resp.Success {
		t.Error("the response's own success flag must be preserved")
	}
}

func TestFetchELibrary_storesTheResponseAndWarnsOnZeroHits(t *testing.T) {
	t.Parallel()
	deps, store, http, log := newDeps(fercNow)
	c := ferc.New(ferc.Config{})
	searchURL := ferc.DefaultELibraryBase + "/Search/AdvancedSearch"
	http.responses[searchURL] = &core.Response{
		StatusCode: 200,
		Body:       []byte(`{"searchHits":[],"totalHits":0,"numHits":0,"success":true}`),
		FetchedAt:  fercFetchedAt,
	}

	res, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch,
		Params: map[string]string{
			ferc.ParamTarget:       ferc.TargetELibrary,
			ferc.ParamDocketPrefix: "QF26",
			ferc.ParamSince:        "2026-07-01",
			ferc.ParamUntil:        "2026-08-05",
		},
	}, deps)
	if err != nil {
		t.Fatalf("fetch error = %v", err)
	}
	// An empty feed must be captured, not discarded: the capture is the
	// evidence that the run happened and found nothing.
	if len(res.ArtifactKeys) != 1 {
		t.Fatalf("artifact keys = %v", res.ArtifactKeys)
	}
	if _, ok := store.get(res.ArtifactKeys[0]); !ok {
		t.Error("nothing was stored")
	}
	if !strings.Contains(res.Notes, "WARNING") {
		t.Errorf("notes = %q, want a warning about the zero-hit response", res.Notes)
	}
	if !log.contains("zero hits") {
		t.Error("the zero-hit condition was not logged")
	}
}

func TestFetchELibrary_parsesHitsIntoDocumentRecords(t *testing.T) {
	t.Parallel()
	deps, store, http, _ := newDeps(fercNow)
	c := ferc.New(ferc.Config{})
	searchURL := ferc.DefaultELibraryBase + "/Search/AdvancedSearch"
	http.responses[searchURL] = &core.Response{
		StatusCode: 200,
		FetchedAt:  fercFetchedAt,
		Body: []byte(`{"success":true,"totalHits":2,"numHits":2,"searchHits":[
			{"acesssionNumber":"20260715-3001","DocketFullNumber":"QF26-1234-000",
			 "DocketFilingDate":"2026-07-15",
			 "CommaDelimitedApplicantsList":"Blue Ridge Solar Holdings, LLC","availCode":"P"},
			{"accessionNumber":"20260716-3002","DocketFullNumber":"QF26-1235-000",
			 "DocketFilingDate":"2026-07-16",
			 "CommaDelimitedApplicantsList":"Permian Wind HoldCo LLC","availCode":"P"}]}`),
	}

	fetch, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch,
		Params: map[string]string{
			ferc.ParamTarget:       ferc.TargetELibrary,
			ferc.ParamDocketPrefix: "QF26",
		},
	}, deps)
	if err != nil {
		t.Fatalf("fetch error = %v", err)
	}
	parsed, err := c.Handle(context.Background(), fetch.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("parse error = %v", err)
	}
	if parsed.RecordCount != 2 {
		t.Fatalf("RecordCount = %d, want 2", parsed.RecordCount)
	}
	for _, e := range fercEnvelopes(t, store) {
		if e.Dataset != ferc.DatasetELibraryDocs {
			t.Errorf("dataset = %q", e.Dataset)
		}
		// ObservedAt is the docket filing date, which is what makes this a
		// daily project-identifier feed rather than a fetch log.
		if e.ObservedAt.IsZero() || e.ObservedAt.Year() != 2026 || e.ObservedAt.Month() != time.July {
			t.Errorf("ObservedAt = %s, want the docket filing date", e.ObservedAt)
		}
		p, _ := e.Payload.(map[string]any)
		if p["accession_number"] == "" {
			t.Errorf("record %s has no accession number", e.RecordID)
		}
		if p["docket_full_number"] == "" {
			t.Errorf("record %s has no docket number", e.RecordID)
		}
	}
}

func TestDiscover_elibraryDefaultsToTheCurrentFilingYearPrefixes(t *testing.T) {
	t.Parallel()
	deps, _, _, _ := newDeps(fercNow) // August 2026
	c := ferc.New(ferc.Config{})
	res, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindDiscover,
		Params: map[string]string{ferc.ParamTarget: ferc.TargetELibrary},
	}, deps)
	if err != nil {
		t.Fatalf("discover error = %v", err)
	}
	prefixes := map[string]bool{}
	for _, j := range res.NextJobs {
		if j.Params[ferc.ParamTarget] != ferc.TargetELibrary {
			t.Errorf("job target = %q", j.Params[ferc.ParamTarget])
		}
		prefixes[j.Params[ferc.ParamDocketPrefix]] = true
		if j.Params[ferc.ParamSince] == "" || j.Params[ferc.ParamUntil] == "" {
			t.Errorf("job has no date window: %+v", j.Params)
		}
	}
	// QF is the qualifying-facility docket family and ER the market-based rate
	// one: the two ownership regimes this package crawls.
	for _, want := range []string{"QF26", "ER26"} {
		if !prefixes[want] {
			t.Errorf("no docket feed for %q; got %v", want, prefixes)
		}
	}
}

func TestFetchELibrary_rejectsAnInvalidDateWindow(t *testing.T) {
	t.Parallel()
	deps, _, _, _ := newDeps(fercNow)
	c := ferc.New(ferc.Config{})
	cases := []map[string]string{
		{ferc.ParamTarget: ferc.TargetELibrary, ferc.ParamSince: "not-a-date"},
		{ferc.ParamTarget: ferc.TargetELibrary, ferc.ParamUntil: "15/08/2026"},
		{ferc.ParamTarget: ferc.TargetELibrary, ferc.ParamSince: "2026-08-05", ferc.ParamUntil: "2026-07-01"},
	}
	for _, params := range cases {
		if _, err := c.Handle(context.Background(), core.Job{Kind: core.KindFetch, Params: params}, deps); err == nil {
			t.Errorf("params %v must be rejected", params)
		}
	}
}

func TestSeeds_coverBothDatasetsAndELibrary(t *testing.T) {
	t.Parallel()
	c := ferc.New(ferc.Config{})
	if c.Name() != ferc.Source {
		t.Errorf("Name() = %q", c.Name())
	}
	seeds := c.Seeds()
	if len(seeds) != 2 {
		t.Fatalf("Seeds() = %d jobs, want 2", len(seeds))
	}
	targets := map[string]bool{}
	for _, s := range seeds {
		if s.Kind != core.KindDiscover || s.ID == "" || s.Source != ferc.Source {
			t.Errorf("bad seed %+v", s)
		}
		targets[s.Params[ferc.ParamTarget]] = true
	}
	if !targets[ferc.TargetDatasets] || !targets[ferc.TargetELibrary] {
		t.Errorf("seeds cover %v, want both targets", targets)
	}
}

func TestHandle_rejectsBadJobs(t *testing.T) {
	t.Parallel()
	deps, _, _, _ := newDeps(fercNow)
	c := ferc.New(ferc.Config{})
	cases := []struct {
		name string
		job  core.Job
	}{
		{"unknown kind", core.Job{Kind: "sideways"}},
		{"fetch with an unknown dataset", core.Job{Kind: core.KindFetch,
			Params: map[string]string{ferc.ParamDataset: "nope"}}},
		{"parse with no dataset", core.Job{Kind: core.KindParse,
			Params: map[string]string{ferc.ParamArtifact: "k"}}},
		{"parse with no artifact", core.Job{Kind: core.KindParse,
			Params: map[string]string{ferc.ParamDataset: ferc.SpecCIDListing.Key}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := c.Handle(context.Background(), tc.job, deps); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestBuildGraph_propagatesAParseFailure(t *testing.T) {
	t.Parallel()
	_, _, err := ferc.BuildGraph(map[string][]byte{
		ferc.SpecForm556Direct.Key: []byte("Wrong,Header\n1,2\n"),
	})
	if err == nil {
		t.Fatal("a malformed export must fail the graph build, not produce an empty graph")
	}
}

// TestParse_ownershipExportsShareOneDatasetWithoutOverwriting is the
// source-level regression test for the part-key collision.
//
// FERC is the worst case in the tree: four different dataset keys — both Form
// 556 ownership exports and both MBR exports — all map to the single
// DatasetOwnershipEdges record dataset (see ParseDatasetBytes), and a run
// fetches them together, so they share a dt= partition on *every* run rather
// than only on a backfill. The batch writer's part counter is per-writer and
// starts at zero, so before writer() passed a discriminator each export wrote
// part-0000 and only the last one survived.
//
// The assertion is on the object store, not on the returned Result: each parse
// reported its own keys and its own count and reported success, which is why
// this went unnoticed.
func TestParse_ownershipExportsShareOneDatasetWithoutOverwriting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	deps, store, _, _ := newDeps(fercNow)
	c := ferc.New(ferc.Config{})

	exports := []struct{ datasetKey, fixture, artifactKey string }{
		{ferc.SpecForm556Direct.Key, "form556_direct_ownership.csv",
			"raw/ferc/form556_direct_ownership/2026/08/05/aaa111-direct.csv"},
		{ferc.SpecForm556Upstream.Key, "form556_upstream_ownership.csv",
			"raw/ferc/form556_upstream_ownership/2026/08/05/bbb222-upstream.csv"},
		{ferc.SpecMBREntitiesToEntities.Key, "mbr_entities_to_entities.csv",
			"raw/ferc/mbr_entities_to_entities/2026/08/05/ccc333-e2e.csv"},
		{ferc.SpecMBREntitiesToGenAssets.Key, "mbr_entities_to_gen_assets.csv",
			"raw/ferc/mbr_entities_to_gen_assets/2026/08/05/ddd444-e2g.csv"},
	}

	total := 0
	for _, e := range exports {
		res, err := c.ParseDatasetBytes(ctx, ferc.ParseInput{
			Body:        readFixture(t, e.fixture),
			DatasetKey:  e.datasetKey,
			SourceURL:   "https://api.data.ferc.gov/v1/dataset/x/download",
			ArtifactKey: e.artifactKey,
			FetchedAt:   fercFetchedAt,
		}, deps)
		if err != nil {
			t.Fatalf("ParseDatasetBytes(%s): %v", e.datasetKey, err)
		}
		if res.RecordCount == 0 {
			t.Fatalf("%s emitted no records; the fixture cannot prove anything", e.datasetKey)
		}
		total += res.RecordCount
	}

	// All four wrote into one dataset, so all four must still be there.
	prefix := "records/ferc/" + ferc.DatasetOwnershipEdges + "/"
	keys, err := store.List(ctx, prefix)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(keys) != len(exports) {
		t.Fatalf("store holds %d objects under %s (%v), want %d — one export overwrote another",
			len(keys), prefix, keys, len(exports))
	}

	// And every record must survive, not merely every object: when two colliding
	// writers emit different part counts the survivor's low-numbered parts
	// overlay the loser's while the loser's high-numbered parts remain, leaving a
	// partition that is a silent blend of two exports.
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
	if survived != total {
		t.Errorf("%d records survived, want %d across the four exports", survived, total)
	}
}
