package txcomptroller_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
	tx "github.com/matt/energy-crawler/internal/sources/txcomptroller"
)

var (
	txFetchedAt = time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	txNow       = time.Date(2026, 8, 6, 9, 0, 0, 0, time.UTC)
)

// parseCSVFixture runs the parse path over a captured CSV mirror.
func parseCSVFixture(t *testing.T, c *tx.Crawler, name tx.TableName, file string) (core.Result, *memStore, *memState, *testLogger) {
	t.Helper()
	deps, store, _, state, log := newDeps(txNow)
	res, err := c.ParseBytes(context.Background(), tx.ParseInput{
		Body:        readFixture(t, file),
		Table:       tx.MustLookup(name),
		Format:      tx.FormatCSV,
		SourceURL:   tx.DefaultCSVBase + "/" + strings.TrimSuffix(file, ".csv") + ".csv",
		ArtifactKey: "raw/txcomptroller/" + string(name) + "/2026/08/05/abc123def456-" + string(name) + ".csv",
		FetchedAt:   txFetchedAt,
	}, deps)
	if err != nil {
		t.Fatalf("ParseBytes(%s) error = %v", name, err)
	}
	return res, store, state, log
}

func txEnvelopes(t *testing.T, store *memStore) []core.Envelope {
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

func txPayload(t *testing.T, e core.Envelope) map[string]any {
	t.Helper()
	m, ok := e.Payload.(map[string]any)
	if !ok {
		t.Fatalf("payload is %T", e.Payload)
	}
	return m
}

// TestParse_kentCountyReinvestmentZone is the live-verified integration
// fixture: a 974-acre reinvestment zone created 2026-06-08 in a county of about
// 700 people, named for a data centre, with no news coverage. If the pipeline
// cannot surface this row, it does not do the thing it exists to do.
func TestParse_kentCountyReinvestmentZone(t *testing.T) {
	t.Parallel()
	c := tx.New(tx.Config{})
	_, store, _, _ := parseCSVFixture(t, c, tx.TableReinvestmentZone, "ch312-abatement-zone-detail.csv")

	var found map[string]any
	var env core.Envelope
	for _, e := range txEnvelopes(t, store) {
		p := txPayload(t, e)
		if name, _ := p["project_name"].(string); strings.Contains(name, "Kent County DC RZ 2026") {
			found, env = p, e
			break
		}
	}
	if found == nil {
		t.Fatal("the Kent County DC RZ 2026 reinvestment zone was not emitted")
	}

	checks := map[string]any{
		"project_name":       "Kent County DC RZ 2026 Reinvestment Zone",
		"government_name":    "Kent County",
		"appraisal_district": "Kent CAD",
		"status":             "Active",
		"zone_acreage":       974.0,
		"created_date":       "2026-06-08",
		"effective_date":     "2026-06-08",
		"expiration_date":    "2031-06-07",
		"submission_date":    "2026-06-10",
		"record_number":      "000019813",
	}
	for k, want := range checks {
		if got := found[k]; got != want {
			t.Errorf("%s = %#v, want %#v", k, got, want)
		}
	}

	// The venue-derived classification: a Chapter 312 zone can be a data
	// centre, and this one is named like one.
	hint, ok := found["project_type_hint"].(map[string]any)
	if !ok {
		t.Fatal("no project_type_hint on the payload")
	}
	if hint["type"] != string(tx.ProjectTypeDataCenter) {
		t.Errorf("project_type_hint.type = %v, want data_center", hint["type"])
	}
	if hint["venue"] != string(tx.TableReinvestmentZone) {
		t.Errorf("project_type_hint.venue = %v", hint["venue"])
	}

	// ObservedAt must be the zone's creation date, not the fetch time: the
	// whole value of this source is that the event predates everything else.
	want := time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC)
	if !env.ObservedAt.Equal(want) {
		t.Errorf("ObservedAt = %s, want the zone creation date %s", env.ObservedAt, want)
	}
	if env.SourceURL == "" || env.FetchedAt.IsZero() || env.ArtifactKey == "" {
		t.Error("record is missing provenance")
	}
}

func TestParse_coverageAndEarlySignalFlagsReachTheRecords(t *testing.T) {
	t.Parallel()
	cases := []struct {
		table     tx.TableName
		file      string
		early     bool
		lagPhrase string
	}{
		{tx.TableReinvestmentZone, "ch312-abatement-zone-detail.csv", true, "precedes the abatement agreement"},
		{tx.TableAbatement, "ch312-abatement.csv", false, "3.7"},
		{tx.TableCh380, "ch380.csv", true, ""},
		{tx.TableAbatementReport, "ch312-abatement-report.csv", false, ""},
	}
	for _, tc := range cases {
		t.Run(string(tc.table), func(t *testing.T) {
			t.Parallel()
			c := tx.New(tx.Config{})
			_, store, _, _ := parseCSVFixture(t, c, tc.table, tc.file)
			envs := txEnvelopes(t, store)
			if len(envs) == 0 {
				t.Fatalf("no records emitted for %s", tc.table)
			}
			cov, ok := txPayload(t, envs[0])["coverage"].(map[string]any)
			if !ok {
				t.Fatal("payload has no coverage object")
			}
			if cov["early_signal"] != tc.early {
				t.Errorf("coverage.early_signal = %v, want %v", cov["early_signal"], tc.early)
			}
			if cov["self_reported"] != true {
				t.Error("coverage.self_reported must be true for every Comptroller register")
			}
			if lag, _ := cov["typical_lag"].(string); lag == "" {
				t.Error("coverage.typical_lag is empty")
			} else if tc.lagPhrase != "" && !strings.Contains(lag, tc.lagPhrase) {
				t.Errorf("coverage.typical_lag = %q, want it to mention %q", lag, tc.lagPhrase)
			}
			if limits, _ := cov["limits"].([]any); len(limits) == 0 {
				t.Error("coverage.limits is empty")
			}
		})
	}
}

func TestParse_forbiddenReloadFieldsNeverReachThePayload(t *testing.T) {
	t.Parallel()
	// A field that changes nightly for every row would put every record into
	// the content hash as "changed" on every crawl.
	body := []byte("Record ID,Reinvestment Zone Name,Submission Date,createdAt,updatedAt\n" +
		"000019813,Kent County DC RZ 2026 Reinvestment Zone,06/10/2026,2026-02-17T12:01:50.000Z,2026-08-05T11:22:02.000Z\n")
	deps, store, _, _, _ := newDeps(txNow)
	c := tx.New(tx.Config{})
	if _, err := c.ParseBytes(context.Background(), tx.ParseInput{
		Body:      body,
		Table:     tx.MustLookup(tx.TableReinvestmentZone),
		Format:    tx.FormatCSV,
		SourceURL: "https://example.invalid/x.csv",
		FetchedAt: txFetchedAt,
	}, deps); err != nil {
		t.Fatal(err)
	}
	envs := txEnvelopes(t, store)
	if len(envs) != 1 {
		t.Fatalf("got %d records, want 1", len(envs))
	}
	raw, _ := txPayload(t, envs[0])["raw"].(map[string]any)
	for _, bad := range []string{"createdAt", "updatedAt"} {
		if _, present := raw[bad]; present {
			t.Errorf("payload.raw carries %q, a database-reload artifact", bad)
		}
	}
	if raw["Submission Date"] != "06/10/2026" {
		t.Errorf("payload.raw lost the real column: %v", raw)
	}
}

func TestParse_writesCheckpointToStateStore(t *testing.T) {
	t.Parallel()
	c := tx.New(tx.Config{})
	_, _, state, _ := parseCSVFixture(t, c, tx.TableCh380, "ch380.csv")

	raw, err := state.GetCheckpoint(context.Background(), tx.Source)
	if err != nil || len(raw) == 0 {
		t.Fatalf("no checkpoint written: %v", err)
	}
	loaded, err := tx.LoadCheckpointState(raw)
	if err != nil {
		t.Fatal(err)
	}
	cp := loaded.Get(tx.TableCh380)
	if cp.ChangeColumn != "lst_upd_ts" {
		t.Errorf("checkpoint change column = %q, want lst_upd_ts", cp.ChangeColumn)
	}
	if cp.LastChange.IsZero() {
		t.Error("checkpoint did not advance from the fixture's lst_upd_ts values")
	}
	if cp.MaxSequence == "" {
		t.Error("checkpoint did not record a max agreement number")
	}
	if !cp.UpdatedAt.Equal(txNow) {
		t.Errorf("checkpoint UpdatedAt = %s, want the injected clock", cp.UpdatedAt)
	}
}

func TestParse_skipCheckpointLeavesTheCursorAlone(t *testing.T) {
	t.Parallel()
	deps, _, _, state, _ := newDeps(txNow)
	c := tx.New(tx.Config{})
	if _, err := c.ParseBytes(context.Background(), tx.ParseInput{
		Body:           readFixture(t, "ch380.csv"),
		Table:          tx.MustLookup(tx.TableCh380),
		Format:         tx.FormatCSV,
		SourceURL:      "https://example.invalid/ch380.csv",
		FetchedAt:      txFetchedAt,
		SkipCheckpoint: true,
	}, deps); err != nil {
		t.Fatal(err)
	}
	if state.puts != 0 {
		t.Errorf("a replay advanced the live cursor %d times", state.puts)
	}
}

func TestParse_isIdempotentAcrossRuns(t *testing.T) {
	t.Parallel()
	c := tx.New(tx.Config{})
	res1, store1, _, _ := parseCSVFixture(t, c, tx.TableReinvestmentZone, "ch312-abatement-zone-detail.csv")
	res2, store2, _, _ := parseCSVFixture(t, c, tx.TableReinvestmentZone, "ch312-abatement-zone-detail.csv")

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
	for _, e := range txEnvelopes(t, store1) {
		if seen[e.RecordID] {
			t.Errorf("duplicate RecordID %s", e.RecordID)
		}
		seen[e.RecordID] = true
	}
}

func TestParse_recordIDsAreNamespacedByTable(t *testing.T) {
	t.Parallel()
	// Chapter 312 record IDs and Chapter 380 agreement numbers are both
	// zero-padded decimals from the same range; without a table namespace they
	// would collide and one register would overwrite the other.
	c := tx.New(tx.Config{})
	_, zoneStore, _, _ := parseCSVFixture(t, c, tx.TableReinvestmentZone, "ch312-abatement-zone.csv")
	_, abateStore, _, _ := parseCSVFixture(t, c, tx.TableAbatement, "ch312-abatement.csv")

	ids := map[string]bool{}
	for _, e := range txEnvelopes(t, zoneStore) {
		ids[e.RecordID] = true
	}
	for _, e := range txEnvelopes(t, abateStore) {
		if ids[e.RecordID] {
			t.Fatalf("RecordID %s collides across two registers", e.RecordID)
		}
	}
}

func TestParse_jsonAPIArtifactProducesTheSameShapeAsCSV(t *testing.T) {
	t.Parallel()
	deps, store, _, _, _ := newDeps(txNow)
	c := tx.New(tx.Config{})
	res, err := c.ParseBytes(context.Background(), tx.ParseInput{
		Body:      readFixture(t, "api-ch312-abatement-zone.json"),
		Table:     tx.MustLookup(tx.TableReinvestmentZone),
		Format:    tx.FormatJSON,
		SourceURL: tx.DefaultAPIBase + "/tables/ch312-abatement-zone",
		FetchedAt: txFetchedAt,
	}, deps)
	if err != nil {
		t.Fatalf("ParseBytes(json) error = %v", err)
	}
	if res.RecordCount != 1 {
		t.Fatalf("RecordCount = %d, want 1 (the captured filtered response)", res.RecordCount)
	}
	p := txPayload(t, txEnvelopes(t, store)[0])
	if p["project_name"] != "Kent County DC RZ 2026 Reinvestment Zone" {
		t.Errorf("project_name = %v", p["project_name"])
	}
	// The API writes snake_case column names; the mapping must reach the same
	// canonical fields the CSV path does.
	if p["government_name"] != "Kent" || p["appraisal_district"] != "Kent CAD" {
		t.Errorf("API column aliases did not map: %v / %v", p["government_name"], p["appraisal_district"])
	}
	if p["effective_date"] != "2026-06-08" {
		t.Errorf("effective_date = %v, want 2026-06-08", p["effective_date"])
	}
}

func TestParse_jetiRecordsCarryTheStatutoryExclusion(t *testing.T) {
	t.Parallel()
	deps, store, _, _, _ := newDeps(txNow)
	c := tx.New(tx.Config{})
	if _, err := c.ParseBytes(context.Background(), tx.ParseInput{
		Body:      readFixture(t, "api-jeti.json"),
		Table:     tx.MustLookup(tx.TableJETI),
		Format:    tx.FormatJSON,
		SourceURL: tx.DefaultAPIBase + "/tables/jeti",
		FetchedAt: txFetchedAt,
	}, deps); err != nil {
		t.Fatal(err)
	}
	envs := txEnvelopes(t, store)
	if len(envs) == 0 {
		t.Fatal("no JETI records")
	}
	for _, e := range envs {
		p := txPayload(t, e)
		hint, _ := p["project_type_hint"].(map[string]any)
		excluded, _ := hint["excluded"].([]any)
		if len(excluded) != 1 || excluded[0] != string(tx.ProjectTypeDataCenter) {
			t.Fatalf("JETI record %s does not exclude data centers: %v", e.RecordID, hint)
		}
		cov, _ := p["coverage"].(map[string]any)
		if cov["excludes_data_centers"] != true {
			t.Fatalf("JETI coverage does not record the exclusion: %v", cov)
		}
		if p["school_district"] == "" {
			t.Errorf("JETI record %s has no school district", e.RecordID)
		}
	}
}

func TestParse_apiFailureIsAnError(t *testing.T) {
	t.Parallel()
	deps, _, _, _, _ := newDeps(txNow)
	c := tx.New(tx.Config{})
	_, err := c.ParseBytes(context.Background(), tx.ParseInput{
		Body:      []byte(`{"success":false,"error":"\"search.regex\" is required","data":null}`),
		Table:     tx.MustLookup(tx.TableReinvestmentZone),
		Format:    tx.FormatJSON,
		SourceURL: "https://example.invalid",
		FetchedAt: txFetchedAt,
	}, deps)
	if !errors.Is(err, tx.ErrAPIFailure) {
		t.Fatalf("error = %v, want one wrapping ErrAPIFailure", err)
	}
	if !strings.Contains(err.Error(), "search.regex") {
		t.Errorf("error %q drops the API's own message", err)
	}
}

func TestQuery_emitsTheCompleteDataTablesDescriptor(t *testing.T) {
	t.Parallel()
	// The live API answers a partial descriptor with
	// 400 {"success":false,"error":"\"search.regex\" is required"}.
	tbl := tx.MustLookup(tx.TableReinvestmentZone)
	q := tx.Query{Table: tbl, Start: 1000, Length: 500, Draw: 3,
		ColumnFilters: map[string]string{"abat_zone_nm": "Kent County DC"}}
	v := q.Values()

	for _, required := range []string{"draw", "start", "length", "search[value]", "search[regex]",
		"order[0][column]", "order[0][dir]"} {
		if !v.Has(required) {
			t.Errorf("missing required parameter %q", required)
		}
	}
	if v.Get("start") != "1000" || v.Get("length") != "500" || v.Get("draw") != "3" {
		t.Errorf("paging parameters wrong: %v", v)
	}
	for i, col := range tbl.APIColumns {
		p := fmt.Sprintf("columns[%d]", i)
		if v.Get(p+"[data]") != col {
			t.Errorf("%s[data] = %q, want %q", p, v.Get(p+"[data]"), col)
		}
		// Every column needs both search keys, even with no filter.
		if !v.Has(p+"[search][value]") || v.Get(p+"[search][regex]") != "false" {
			t.Errorf("%s is missing its search descriptor", p)
		}
		if col == "abat_zone_nm" && v.Get(p+"[search][value]") != "Kent County DC" {
			t.Errorf("%s[search][value] = %q, want the filter", p, v.Get(p+"[search][value]"))
		}
	}

	// The URL must be stable so a conditional key derived from it is stable.
	u1 := q.URL(tx.DefaultAPIBase)
	for range 20 {
		if q.URL(tx.DefaultAPIBase) != u1 {
			t.Fatal("Query.URL is not deterministic")
		}
	}
	if !strings.HasPrefix(u1, tx.DefaultAPIBase+"/tables/ch312-abatement-zone?") {
		t.Errorf("URL = %q", u1)
	}
}

func TestAPIResponse_downloadLinkIsPolymorphic(t *testing.T) {
	t.Parallel()
	// Verified live: the reinvestment-zone table returns an array of two URLs
	// and JETI returns a bare string, from the same API.
	cases := []struct {
		name string
		body string
		want []string
	}{
		{
			"array, as the zone table returns",
			`{"success":true,"downloadLink":["https://a/x.csv","https://a/x-detail.csv"]}`,
			[]string{"https://a/x.csv", "https://a/x-detail.csv"},
		},
		{
			"bare string, as JETI returns",
			`{"success":true,"downloadLink":"https://a/jeti.csv"}`,
			[]string{"https://a/jeti.csv"},
		},
		{"absent", `{"success":true}`, nil},
		{"null", `{"success":true,"downloadLink":null}`, nil},
		{"unexpected shape is ignored, not fatal", `{"success":true,"downloadLink":{"a":1}}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var r tx.APIResponse
			if err := json.Unmarshal([]byte(tc.body), &r); err != nil {
				t.Fatalf("Unmarshal error = %v", err)
			}
			got := r.DownloadLinks()
			if len(got) != len(tc.want) {
				t.Fatalf("DownloadLinks() = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("DownloadLinks()[%d] = %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestAPIResponse_numbersDoNotBecomeExponentNotation(t *testing.T) {
	t.Parallel()
	var r tx.APIResponse
	if err := json.Unmarshal([]byte(
		`{"success":true,"data":[{"id":19813,"prop_val_am":1234567.5,"flag":true,"nothing":null}]}`), &r); err != nil {
		t.Fatal(err)
	}
	row := r.Rows()[0]
	want := map[string]string{"id": "19813", "prop_val_am": "1234567.5", "flag": "true", "nothing": ""}
	for k, v := range want {
		if row[k] != v {
			t.Errorf("row[%q] = %q, want %q", k, row[k], v)
		}
	}
}

func TestDiscover_prefersCSVMirrorsAndPrioritisesEarlySignals(t *testing.T) {
	t.Parallel()
	deps, _, _, _, _ := newDeps(txNow)
	c := tx.New(tx.Config{})
	res, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("discover error = %v", err)
	}
	if len(res.NextJobs) != 5 {
		t.Fatalf("enqueued %d jobs, want one per table", len(res.NextJobs))
	}
	first := res.NextJobs[0]
	if first.Params[tx.ParamTable] != string(tx.TableReinvestmentZone) {
		t.Errorf("first fetch is %q, want the reinvestment zones", first.Params[tx.ParamTable])
	}
	if first.Priority <= 0 {
		t.Error("early-signal tables must carry a higher priority")
	}
	for _, j := range res.NextJobs {
		if j.Kind != core.KindFetch || j.ID == "" {
			t.Errorf("bad job %+v", j)
		}
		name := tx.TableName(j.Params[tx.ParamTable])
		tbl := tx.MustLookup(name)
		wantFormat := tx.FormatCSV
		if !tbl.HasCSVMirror {
			wantFormat = tx.FormatJSON
		}
		if j.Params[tx.ParamFormat] != wantFormat {
			t.Errorf("table %s scheduled as %q, want %q", name, j.Params[tx.ParamFormat], wantFormat)
		}
		if name == tx.TableAbatement && j.Priority > 0 {
			t.Error("the lagging abatement register must not be prioritised")
		}
	}
}

func TestDiscover_preferAPISkipsTheMirrors(t *testing.T) {
	t.Parallel()
	deps, _, _, _, _ := newDeps(txNow)
	c := tx.New(tx.Config{PreferAPI: true, Tables: []tx.TableName{tx.TableCh380}})
	res, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.NextJobs) != 1 {
		t.Fatalf("jobs = %d", len(res.NextJobs))
	}
	if got := res.NextJobs[0].Params[tx.ParamFormat]; got != tx.FormatJSON {
		t.Errorf("format = %q, want json", got)
	}
	if u := res.NextJobs[0].Params[tx.ParamURL]; !strings.Contains(u, "api.comptroller.texas.gov") {
		t.Errorf("url = %q, want the API", u)
	}
}

// TestFetch_fallsBackToTheAPIWhenTheMirrorIsGone is the "2,000-row cap"
// requirement in its real form. The specification said the API caps at 2,000
// rows with no offset and that the CSV mirrors are the full-pull path; live,
// the API pages correctly and it is a *mirror* that can disappear — JETI's
// returns AccessDenied. The crawler therefore has to survive either side
// failing, and this test exercises the mirror-to-API direction.
func TestFetch_fallsBackToTheAPIWhenTheMirrorIsGone(t *testing.T) {
	t.Parallel()
	deps, store, http, _, log := newDeps(txNow)
	c := tx.New(tx.Config{})
	tbl := tx.MustLookup(tx.TableReinvestmentZone)

	mirror := tbl.PreferredCSVURL(tx.DefaultCSVBase)
	http.responses[mirror] = &core.Response{
		StatusCode: 403,
		Headers:    map[string]string{"Content-Type": "application/xml"},
		Body:       []byte(`<?xml version="1.0"?><Error><Code>AccessDenied</Code></Error>`),
		FetchedAt:  txFetchedAt,
	}
	// The API answers the whole table in one page.
	apiURL := tx.Query{Table: tbl, Length: 1000, Draw: 1}.URL(tx.DefaultAPIBase)
	http.responses[apiURL] = &core.Response{
		StatusCode: 200,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       readFixture(t, "api-ch312-abatement-zone.json"),
		FetchedAt:  txFetchedAt,
	}

	res, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch,
		Params: map[string]string{
			tx.ParamTable:  string(tx.TableReinvestmentZone),
			tx.ParamURL:    mirror,
			tx.ParamFormat: tx.FormatCSV,
		},
	}, deps)
	if err != nil {
		t.Fatalf("fetch error = %v", err)
	}
	if !log.contains("falling back to the API") {
		t.Error("the fallback was not logged")
	}
	if len(res.ArtifactKeys) != 1 || !strings.HasSuffix(res.ArtifactKeys[0], ".json") {
		t.Fatalf("artifact keys = %v, want a JSON capture", res.ArtifactKeys)
	}
	if _, ok := store.get(res.ArtifactKeys[0]); !ok {
		t.Error("nothing was stored")
	}
	if got := res.NextJobs[0].Params[tx.ParamFormat]; got != tx.FormatJSON {
		t.Errorf("parse job format = %q, want json", got)
	}
	// The XML error document must never be stored as a CSV artifact.
	for _, k := range store.keys() {
		if strings.HasSuffix(k, ".csv") {
			t.Errorf("an AccessDenied XML body was stored under %q", k)
		}
	}
}

func TestFetch_pagesTheAPIUntilTheReportedTotalIsReached(t *testing.T) {
	t.Parallel()
	// Guards against an undocumented server-side cap silently truncating a
	// pull: the crawler must keep requesting until recordsTotal is satisfied.
	deps, store, http, _, _ := newDeps(txNow)
	c := tx.New(tx.Config{PreferAPI: true, PageLimit: 2})
	tbl := tx.MustLookup(tx.TableJETI)

	const total = 5
	for page, start := 0, 0; start < total; page, start = page+1, start+2 {
		u := tx.Query{Table: tbl, Start: start, Length: 2, Draw: page + 1}.URL(tx.DefaultAPIBase)
		var rows []map[string]any
		for i := start; i < min(start+2, total); i++ {
			rows = append(rows, map[string]any{
				"id":              fmt.Sprintf("J%04d", i+1),
				"school_district": "District " + strconv.Itoa(i),
				"applicant":       "Applicant " + strconv.Itoa(i),
			})
		}
		body, _ := json.Marshal(map[string]any{
			"draw": page + 1, "recordsTotal": total, "recordsFiltered": total,
			"data": rows, "success": true,
		})
		http.responses[u] = &core.Response{StatusCode: 200, Body: body, FetchedAt: txFetchedAt}
	}

	res, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindFetch,
		Params: map[string]string{tx.ParamTable: string(tx.TableJETI)},
	}, deps)
	if err != nil {
		t.Fatalf("fetch error = %v", err)
	}
	body, _ := store.get(res.ArtifactKeys[0])
	var merged tx.APIResponse
	if err := json.Unmarshal(body, &merged); err != nil {
		t.Fatal(err)
	}
	if len(merged.Data) != total {
		t.Errorf("stored %d rows, want all %d across pages", len(merged.Data), total)
	}
	if merged.RecordsTotal != total {
		t.Errorf("RecordsTotal = %d", merged.RecordsTotal)
	}
	// Every page must have been requested with a distinct offset.
	starts := map[string]bool{}
	for _, u := range http.requestedURLs() {
		parsed, err := url.Parse(u)
		if err != nil {
			t.Fatal(err)
		}
		starts[parsed.Query().Get("start")] = true
	}
	for _, want := range []string{"0", "2", "4"} {
		if !starts[want] {
			t.Errorf("no request used start=%s; offsets: %v", want, starts)
		}
	}
}

func TestFetch_reFetchingAStoredArtifactIsANotModifiedNoOp(t *testing.T) {
	t.Parallel()
	deps, store, http, _, _ := newDeps(txNow)
	c := tx.New(tx.Config{})
	tbl := tx.MustLookup(tx.TableCh380)
	u := tbl.PreferredCSVURL(tx.DefaultCSVBase)
	http.responses[u] = &core.Response{
		StatusCode: 200,
		Body:       readFixture(t, "ch380.csv"),
		FetchedAt:  txFetchedAt,
	}
	job := core.Job{Kind: core.KindFetch, Params: map[string]string{
		tx.ParamTable: string(tx.TableCh380), tx.ParamURL: u, tx.ParamFormat: tx.FormatCSV,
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

func TestHandle_rejectsBadJobs(t *testing.T) {
	t.Parallel()
	deps, _, _, _, _ := newDeps(txNow)
	c := tx.New(tx.Config{})
	cases := []struct {
		name string
		job  core.Job
	}{
		{"unknown kind", core.Job{Kind: "sideways"}},
		{"fetch with no table", core.Job{Kind: core.KindFetch}},
		{"fetch with an unknown table", core.Job{Kind: core.KindFetch,
			Params: map[string]string{tx.ParamTable: "ch999"}}},
		{"parse with no artifact", core.Job{Kind: core.KindParse,
			Params: map[string]string{tx.ParamTable: string(tx.TableCh380)}}},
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

func TestNew_zeroConfigIsProduction(t *testing.T) {
	t.Parallel()
	c := tx.New(tx.Config{})
	if c.Name() != tx.Source {
		t.Errorf("Name() = %q", c.Name())
	}
	seeds := c.Seeds()
	if len(seeds) != 1 || seeds[0].Kind != core.KindDiscover || seeds[0].ID == "" {
		t.Errorf("Seeds() = %+v", seeds)
	}
	if tx.JobID(core.KindFetch, map[string]string{"a": "1", "b": "2"}) !=
		tx.JobID(core.KindFetch, map[string]string{"b": "2", "a": "1"}) {
		t.Error("JobID depends on map iteration order")
	}
}

// TestParseBytes_twoExportsOfOneTableInOnePartitionBothSurvive is the
// source-level regression test for the part-key collision.
//
// The fan-out dimension is the artifact, not the table: every capture of a
// table is its own artifact and so its own parse job, and the partition is the
// artifact's fetch time. Two captures of one table on one day — the scheduled
// crawl plus an operator re-run, or a paged export split across requests —
// therefore put two writers in a single dt= partition. The batch writer's part
// counter is per-writer and starts at zero, so before ParseBytes passed a
// discriminator both wrote part-0000 and the second silently replaced the
// first.
//
// The assertion is on the object store rather than on the returned Result:
// each parse returned its own RecordKeys and RecordCount and no error, so the
// loss left no trace in anything the worker logged.
func TestParseBytes_twoExportsOfOneTableInOnePartitionBothSurvive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	deps, store, _, _, _ := newDeps(txNow)
	c := tx.New(tx.Config{})
	table := tx.MustLookup(tx.TableReinvestmentZone)
	body := readFixture(t, "ch312-abatement-zone-detail.csv")

	// One table, one fetch date, two artifacts: the collision case.
	artifacts := []string{
		"raw/txcomptroller/reinvestment_zone/2026/08/05/aaa111-morning.csv",
		"raw/txcomptroller/reinvestment_zone/2026/08/05/bbb222-rerun.csv",
	}
	perExport := make([]int, len(artifacts))
	for i, key := range artifacts {
		res, err := c.ParseBytes(ctx, tx.ParseInput{
			Body:        body,
			Table:       table,
			Format:      tx.FormatCSV,
			SourceURL:   tx.DefaultCSVBase + "/ch312-abatement-zone-detail.csv",
			ArtifactKey: key,
			FetchedAt:   txFetchedAt,
		}, deps)
		if err != nil {
			t.Fatalf("ParseBytes(%s): %v", key, err)
		}
		perExport[i] = res.RecordCount
		if perExport[i] == 0 {
			t.Fatalf("%s emitted no records; the fixture cannot prove anything", key)
		}
	}

	prefix := "records/" + tx.Source + "/" + table.Dataset + "/"
	keys, err := store.List(ctx, prefix)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(keys) != len(artifacts) {
		t.Fatalf("store holds %d objects (%v), want %d — one export overwrote another",
			len(keys), keys, len(artifacts))
	}

	// Distinct objects are not enough: when two colliding writers emit
	// different part counts the survivor's low-numbered parts overlay the
	// loser's and the rest are left orphaned, so count the records back.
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
	if want := perExport[0] + perExport[1]; survived != want {
		t.Errorf("%d records survived, want %d (%d from the first export + %d from the second)",
			survived, want, perExport[0], perExport[1])
	}
}
