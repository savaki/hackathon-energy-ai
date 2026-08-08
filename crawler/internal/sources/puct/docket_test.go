package puct_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
	"github.com/matt/energy-crawler/internal/sources/puct"
)

// BuildFilingsQuery must emit the complete form field set. A partial
// submission is answered with a redirect back to the form, so a missing empty
// field costs the whole result set.
func TestBuildFilingsQuery_sendsEveryFormFieldIncludingEmpties(t *testing.T) {
	t.Parallel()
	v := puct.BuildFilingsQuery("35077", 1)

	// Exactly the fields on the live <form action="/search/search/">.
	required := []string{
		"UtilityType", "ControlNumber", "ItemMatch", "FilingParty", "DocumentType",
		"ItemNumber", "DateFiledFrom", "DateFiledTo", "Description",
		"FilingDescription", "UtilityName", "CCN_REG_NUM",
	}
	for _, k := range required {
		if _, ok := v[k]; !ok {
			t.Errorf("query is missing %q; an incomplete parameter set is answered with a 302", k)
		}
	}
	if got := v.Get("ControlNumber"); got != "35077" {
		t.Errorf("ControlNumber = %q", got)
	}
	if got := v.Get("ItemMatch"); got != "Equal" {
		t.Errorf("ItemMatch = %q, want Equal", got)
	}
	if got := v.Get("SortOrder"); got != "Ascending" {
		t.Errorf("SortOrder = %q, want Ascending", got)
	}
	// Page is omitted on page 1, matching the site's own links.
	if _, ok := v["Page"]; ok {
		t.Error("Page must be omitted for page 1")
	}
	if got := puct.BuildFilingsQuery("35077", 3).Get("Page"); got != "3" {
		t.Errorf("Page = %q, want 3", got)
	}
	// Emptiness must be preserved, not pruned.
	if got := v.Get("FilingParty"); got != "" {
		t.Errorf("FilingParty = %q, want empty-but-present", got)
	}
}

// The endpoint trap: /search/search/ is a normalising redirect, and
// /search/filings/ is the results path — the inverse of docs/SOURCES.md.
func TestDocketCrawler_searchRedirectIs302AndResolvesToTheResultsPath(t *testing.T) {
	t.Parallel()

	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case puct.PathSearchRedirect:
			// Live behaviour: always 302, dropping most parameters and
			// normalising the rest.
			http.Redirect(w, r, puct.PathFilings+
				"?ControlNumber="+r.URL.Query().Get("ControlNumber")+
				"&ItemMatch=Equal&SortOrder=Ascending", http.StatusFound)
		case puct.PathFilings:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(fixture(t, "docket_35077.html"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	deps := testDeps(t, nil, nil)
	c := puct.NewDocket(puct.DocketConfig{BaseURL: srv.URL})

	// Following the redirect endpoint lands on the results path.
	resp, err := deps.HTTP.Do(context.Background(), core.Request{
		Method: "GET", URL: c.SearchRedirectURL("35077", 1),
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	final, err := url.Parse(resp.FinalURL)
	if err != nil {
		t.Fatal(err)
	}
	if final.Path != puct.PathFilings {
		t.Errorf("final path = %q, want %q", final.Path, puct.PathFilings)
	}
	if len(paths) != 2 || paths[0] != puct.PathSearchRedirect || paths[1] != puct.PathFilings {
		t.Errorf("request path sequence = %v, want [%s %s]",
			paths, puct.PathSearchRedirect, puct.PathFilings)
	}
	if _, err := c.ParseDocket(resp.Body, resp.FinalURL, "35077"); err != nil {
		t.Fatalf("the redirect target must carry the results table: %v", err)
	}

	// The crawler's own URL goes straight to the results path, no redirect.
	u, err := url.Parse(c.FilingsURL("35077", 1))
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != puct.PathFilings {
		t.Errorf("FilingsURL path = %q, want %q", u.Path, puct.PathFilings)
	}
}

func TestDocketCrawler_parsesTheLiveFixture(t *testing.T) {
	t.Parallel()
	c := puct.NewDocket(puct.DocketConfig{BaseURL: "https://example.invalid"})
	filings, err := c.ParseDocket(fixture(t, "docket_35077.html"), "https://example.invalid", "35077")
	if err != nil {
		t.Fatalf("ParseDocket: %v", err)
	}
	if len(filings) != 18 {
		t.Fatalf("got %d filings, want 18", len(filings))
	}
	first := filings[0]
	// The docket view omits the control number; it is filled from the job.
	if first.ControlNumber != "35077" {
		t.Errorf("ControlNumber = %q, want 35077 (filled from the query)", first.ControlNumber)
	}
	if first.ItemNumber != "543" || first.FileStamp != "4/24/2015" {
		t.Errorf("first row = %+v", first)
	}
	if first.Party != "LCRA TRANSMISSION SERVICES CORPORATION" {
		t.Errorf("Party = %q", first.Party)
	}
	if !strings.Contains(first.DocumentsURL, "itemNumber=543") {
		t.Errorf("DocumentsURL = %q", first.DocumentsURL)
	}
}

// The docket table has a different column set from the daily feed; using the
// daily headers against it must fail loudly rather than silently return zero.
func TestDocketCrawler_dailyColumnsDoNotMatchTheDocketTable(t *testing.T) {
	t.Parallel()
	daily := puct.NewDailyFilings(puct.DailyConfig{})
	_, err := daily.ParseDaily(fixture(t, "docket_35077.html"), "x")
	if !errors.Is(err, puct.ErrNoResultsTable) {
		t.Fatalf("err = %v, want ErrNoResultsTable", err)
	}
	docket := puct.NewDocket(puct.DocketConfig{})
	if _, err := docket.ParseDocket(fixture(t, "daily_filings.html"), "x", "1"); !errors.Is(err, puct.ErrNoResultsTable) {
		t.Fatalf("err = %v, want ErrNoResultsTable", err)
	}
	if len(puct.DailyColumns) != 7 || len(puct.DocketColumns) != 5 {
		t.Errorf("column sets changed: daily=%v docket=%v", puct.DailyColumns, puct.DocketColumns)
	}
}

// docketServer serves the docket fixture at PathFilings.
func docketServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != puct.PathFilings {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(fixture(t, "docket_35077.html"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDocketCrawler_emitsAgreementRecordsOnlyForRealAgreements(t *testing.T) {
	t.Parallel()
	srv := docketServer(t)
	store := newMemStore()
	deps := testDeps(t, store, nil)
	c := puct.NewDocket(puct.DocketConfig{BaseURL: srv.URL, ControlNumbers: []string{"35077"}})
	ctx := context.Background()

	disc, err := c.Handle(ctx, core.Job{Kind: core.KindDiscover}, deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(disc.NextJobs) != 1 {
		t.Fatalf("got %d fetch jobs, want 1", len(disc.NextJobs))
	}
	fetchRes, err := c.Handle(ctx, disc.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	var parseJob core.Job
	for _, j := range fetchRes.NextJobs {
		if j.Kind == core.KindParse {
			parseJob = j
		}
	}
	if parseJob.ID == "" {
		t.Fatal("fetch enqueued no parse job")
	}
	parseRes, err := c.Handle(ctx, parseJob, deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	filings := envelopesFor(t, store, parseRes.RecordKeys, puct.DatasetDocketFiling)
	agreements := envelopesFor(t, store, parseRes.RecordKeys, puct.DatasetInterconnectionAgreement)

	// Every row is kept as a plain filing, so a parser miss loses nothing.
	if len(filings) != 18 {
		t.Errorf("docket_filing records = %d, want 18 (one per row)", len(filings))
	}
	// The three non-agreements in the fixture must not become agreements.
	if len(agreements) != 15 {
		t.Errorf("interconnection_agreement records = %d, want 15", len(agreements))
	}
	if parseRes.RecordCount != len(filings)+len(agreements) {
		t.Errorf("RecordCount = %d, want %d", parseRes.RecordCount, len(filings)+len(agreements))
	}

	// Spot-check that the structured parties made it into the payload.
	var found bool
	for _, e := range agreements {
		m, _ := e.Payload.(map[string]any)
		ag, _ := m["agreement"].(map[string]any)
		if ag["generator"] == "BT Cantwell Solar, LLC" {
			found = true
			if ag["tdu"] != "AEP Texas Inc." {
				t.Errorf("tdu = %v, want AEP Texas Inc.", ag["tdu"])
			}
		}
	}
	if !found {
		t.Error("did not find the BT Cantwell Solar agreement in the emitted records")
	}
}

// envelopesFor reads back every envelope written under one dataset.
func envelopesFor(t *testing.T, store *memStore, keys []string, dataset string) []core.Envelope {
	t.Helper()
	var out []core.Envelope
	for _, k := range keys {
		if !strings.Contains(k, "/"+dataset+"/") {
			continue
		}
		b, ok := store.get(k)
		if !ok {
			t.Fatalf("record key %s not stored", k)
		}
		envs, err := records.ReadBatch(strings.NewReader(string(b)))
		if err != nil {
			t.Fatalf("ReadBatch(%s): %v", k, err)
		}
		out = append(out, envs...)
	}
	return out
}

func TestDocketCrawler_paginationFansOutFromPagerLinks(t *testing.T) {
	t.Parallel()
	// A results page carrying a pager, as the live page does.
	page := `<html><body><table>
<tr><th>Item</th><th>File Stamp</th><th>Party</th><th>Item Type</th><th>Filing Description</th></tr>
<tr><td>1</td><td>1/1/2020</td><td>ONCOR</td><td>PRJ</td><td>SUPPLEMENTARY COMPLAINT</td></tr>
</table>
<ul class="pagedList">
<li><a href="/search/filings/?ControlNumber=35077&amp;ItemMatch=Equal&amp;SortOrder=Ascending&amp;Page=2">2</a></li>
<li><a href="/search/filings/?ControlNumber=35077&amp;ItemMatch=Equal&amp;SortOrder=Ascending&amp;Page=3">3</a></li>
</ul></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(page))
	}))
	defer srv.Close()

	deps := testDeps(t, nil, nil)
	c := puct.NewDocket(puct.DocketConfig{BaseURL: srv.URL, ControlNumbers: []string{"35077"}})
	res, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch, Params: map[string]string{"control_number": "35077", "page": "1"},
	}, deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}

	var pages []string
	for _, j := range res.NextJobs {
		if j.Kind == core.KindFetch {
			pages = append(pages, j.Params["page"])
		}
	}
	sort.Strings(pages)
	if strings.Join(pages, ",") != "2,3" {
		t.Errorf("fanned out to pages %v, want [2 3]", pages)
	}
}

func TestDocketCrawler_paginationDoesNotRecurseFromLaterPages(t *testing.T) {
	t.Parallel()
	page := `<html><body><table>
<tr><th>Item</th><th>File Stamp</th><th>Party</th><th>Item Type</th><th>Filing Description</th></tr>
<tr><td>1</td><td>1/1/2020</td><td>ONCOR</td><td>PRJ</td><td>SUPPLEMENTARY COMPLAINT</td></tr>
</table>
<a href="/search/filings/?Page=2">2</a><a href="/search/filings/?Page=3">3</a>
</body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(page))
	}))
	defer srv.Close()

	deps := testDeps(t, nil, nil)
	c := puct.NewDocket(puct.DocketConfig{BaseURL: srv.URL})
	res, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch, Params: map[string]string{"control_number": "35077", "page": "2"},
	}, deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	for _, j := range res.NextJobs {
		if j.Kind == core.KindFetch {
			t.Fatalf("page 2 fanned out again to page %s; only page 1 may paginate", j.Params["page"])
		}
	}
}

func TestDocketCrawler_defaultsToTheThreeStandingDockets(t *testing.T) {
	t.Parallel()
	c := puct.NewDocket(puct.DocketConfig{})
	got := c.Config().ControlNumbers
	want := []string{
		puct.DocketInterconnectionAgreements,
		puct.DocketLargeLoadDemandManagement,
		puct.DocketERCOTReports,
	}
	if len(got) != len(want) {
		t.Fatalf("dockets = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("dockets[%d] = %s, want %s", i, got[i], want[i])
		}
	}
	if want[0] != "35077" || want[1] != "58482" || want[2] != "55999" {
		t.Errorf("docket constants drifted: %v", want)
	}
}

func TestDocketCrawler_badJobParams(t *testing.T) {
	t.Parallel()
	deps := testDeps(t, nil, nil)
	c := puct.NewDocket(puct.DocketConfig{})
	tests := []struct {
		name string
		job  core.Job
	}{
		{"unknown kind", core.Job{Kind: core.JobKind("nope")}},
		{"fetch without control number", core.Job{Kind: core.KindFetch}},
		{"fetch with bad page", core.Job{Kind: core.KindFetch,
			Params: map[string]string{"control_number": "35077", "page": "0"}}},
		{"parse without params", core.Job{Kind: core.KindParse}},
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

func TestDocketCrawler_reparseIsIdempotent(t *testing.T) {
	t.Parallel()
	srv := docketServer(t)
	store := newMemStore()
	deps := testDeps(t, store, nil)
	c := puct.NewDocket(puct.DocketConfig{BaseURL: srv.URL, ControlNumbers: []string{"35077"}})
	ctx := context.Background()

	fetchRes, err := c.Handle(ctx, core.Job{
		Kind: core.KindFetch, Params: map[string]string{"control_number": "35077", "page": "1"},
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

	ids := func() []string {
		res, err := c.Handle(ctx, parseJob, deps)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		var out []string
		for _, e := range envelopesFor(t, store, res.RecordKeys, puct.DatasetDocketFiling) {
			out = append(out, e.RecordID)
		}
		for _, e := range envelopesFor(t, store, res.RecordKeys, puct.DatasetInterconnectionAgreement) {
			out = append(out, e.RecordID)
		}
		return out
	}

	first, second := ids(), ids()
	if len(first) == 0 {
		t.Fatal("no records emitted")
	}
	if fmt.Sprint(first) != fmt.Sprint(second) {
		t.Fatalf("record ids changed on re-parse:\n%v\n%v", first, second)
	}
	seen := map[string]int{}
	for _, id := range first {
		seen[id]++
	}
	// A filing and its agreement share a natural key but differ by dataset, so
	// each id must still appear exactly once.
	for id, n := range seen {
		if n > 1 {
			t.Errorf("RecordID %s emitted %d times in one parse", id, n)
		}
	}
}

func TestDocumentURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                       string
		cn, item, docID, ext, want string
	}{
		{"pdf", "35077", "2000", "1446273", "PDF",
			"https://interchange.puc.texas.gov/Documents/35077_2000_1446273.PDF"},
		{"zip is real and must not be assumed away", "35077", "2000", "1446272", "ZIP",
			"https://interchange.puc.texas.gov/Documents/35077_2000_1446272.ZIP"},
		{"leading dot tolerated", "1", "2", "3", ".pdf",
			"https://interchange.puc.texas.gov/Documents/1_2_3.PDF"},
		{"empty extension defaults to PDF", "1", "2", "3", "",
			"https://interchange.puc.texas.gov/Documents/1_2_3.PDF"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := puct.DocumentURL("https://interchange.puc.texas.gov", tt.cn, tt.item, tt.docID, tt.ext)
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseDocuments_liveFixture(t *testing.T) {
	t.Parallel()
	docs, err := puct.ParseDocuments(strings.NewReader(string(fixture(t, "documents_35077_2000.html"))), "x")
	if err != nil {
		t.Fatalf("ParseDocuments: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("got %d documents, want 2", len(docs))
	}
	byType := map[string]puct.Document{}
	for _, d := range docs {
		byType[d.Type] = d
	}
	zip, ok := byType["ZIP"]
	if !ok {
		t.Fatal("the ZIP document was dropped; the extension is not always PDF")
	}
	if zip.URL != "https://interchange.puc.texas.gov/Documents/35077_2000_1446272.ZIP" {
		t.Errorf("ZIP url = %q", zip.URL)
	}
	if zip.DocumentID != "1446272" {
		t.Errorf("ZIP DocumentID = %q, want 1446272", zip.DocumentID)
	}
	pdf := byType["PDF"]
	if pdf.URL != "https://interchange.puc.texas.gov/Documents/35077_2000_1446273.PDF" {
		t.Errorf("PDF url = %q", pdf.URL)
	}
	if pdf.Description != "Pages 1 to 67" {
		t.Errorf("PDF description = %q", pdf.Description)
	}
}

func TestParseDocuments_noDocumentsIsNotAnError(t *testing.T) {
	t.Parallel()
	docs, err := puct.ParseDocuments(strings.NewReader("<html><body>no table</body></html>"), "x")
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if len(docs) != 0 {
		t.Errorf("got %d documents, want 0", len(docs))
	}
}

func TestDocketCrawler_seedsAreDeterministic(t *testing.T) {
	t.Parallel()
	a := puct.NewDocket(puct.DocketConfig{}).Seeds()
	b := puct.NewDocket(puct.DocketConfig{}).Seeds()
	if len(a) != 1 || a[0].ID == "" || a[0].ID != b[0].ID {
		t.Fatalf("seeds not deterministic: %+v vs %+v", a, b)
	}
	if a[0].Source != puct.NameDocket {
		t.Errorf("Source = %q, want %q", a[0].Source, puct.NameDocket)
	}
}

// TestDocketCrawler_twoDocketsInOnePartitionBothSurvive is the source-level
// regression test for the part-key collision.
//
// Every (control number, page) is its own parse job, and they all write
// DatasetDocketFiling and DatasetInterconnectionAgreement into the partition of
// their fetch date. The batch writer's part counter is per-writer and starts at
// zero, so before parse passed a discriminator every docket wrote part-0000 and
// only the last one to run survived — for both datasets at once.
//
// It asserts on the object store rather than on the returned Result: each parse
// reported its own RecordKeys and RecordCount and reported success, which is
// precisely why the loss was invisible.
func TestDocketCrawler_twoDocketsInOnePartitionBothSurvive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newMemStore()
	deps := testDeps(t, store, nil)
	c := puct.NewDocket(puct.DocketConfig{})

	body := fixture(t, "docket_35077.html")
	fetchedAt := time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC)

	// Two parse jobs reading two different artifacts, as two dockets fetched in
	// one run would be. They deliberately share a fetch date, hence a partition.
	arts := []struct{ key, controlNumber string }{
		{"raw/puct/docket/2026/08/06/aaa111-35077-p1.html", "35077"},
		{"raw/puct/docket/2026/08/06/bbb222-35077-p2.html", "35077"},
	}
	for _, a := range arts {
		if err := store.Put(ctx, a.key, bytes.NewReader(body), map[string]string{
			"source_url": "https://interchange.puc.texas.gov/search/filings/?ControlNumber=" + a.controlNumber,
			"fetched_at": fetchedAt.Format(time.RFC3339),
		}); err != nil {
			t.Fatalf("seed artifact %s: %v", a.key, err)
		}
	}

	perJob := make([]int, len(arts))
	for i, a := range arts {
		res, err := c.Handle(ctx, core.Job{Kind: core.KindParse, Params: map[string]string{
			"artifact": a.key, "control_number": a.controlNumber,
		}}, deps)
		if err != nil {
			t.Fatalf("parse %s: %v", a.key, err)
		}
		perJob[i] = res.RecordCount
		if perJob[i] == 0 {
			t.Fatalf("parse of %s emitted no records; the fixture cannot prove anything", a.key)
		}
	}

	// Both writers of both datasets must have survived as distinct objects.
	for _, dataset := range []string{puct.DatasetDocketFiling, puct.DatasetInterconnectionAgreement} {
		prefix := "records/puct/" + dataset + "/"
		keys, err := store.List(ctx, prefix)
		if err != nil {
			t.Fatalf("list %s: %v", prefix, err)
		}
		if len(keys) == 0 {
			continue // this fixture produced nothing for this dataset
		}
		if len(keys) != len(arts) {
			t.Errorf("%s holds %d objects (%v), want %d — one docket overwrote another",
				prefix, len(keys), keys, len(arts))
		}
	}

	// And the records themselves must all still be there.
	var survived int
	for _, dataset := range []string{puct.DatasetDocketFiling, puct.DatasetInterconnectionAgreement} {
		keys, err := store.List(ctx, "records/puct/"+dataset+"/")
		if err != nil {
			t.Fatalf("list: %v", err)
		}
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
	}
	if want := perJob[0] + perJob[1]; survived != want {
		t.Errorf("%d records survived, want %d", survived, want)
	}
}
