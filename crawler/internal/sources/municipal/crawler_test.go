package municipal_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
	"github.com/matt/energy-crawler/internal/sources/municipal"
)

// austinKey is the catalog key every job in these tests names.
var austinKey = municipal.Austin.Key()

// discoverJob returns the crawler's own seed, failing if the shape changes.
func discoverJob(t *testing.T, c *municipal.Crawler) core.Job {
	t.Helper()
	seeds := c.Seeds()
	if len(seeds) != 1 {
		t.Fatalf("Seeds() = %d jobs, want 1", len(seeds))
	}
	return seeds[0]
}

func TestSeeds_singleDiscoverJob(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{})
	job := discoverJob(t, c)
	if job.Source != municipal.SocrataName {
		t.Errorf("seed Source = %q, want %q", job.Source, municipal.SocrataName)
	}
	if job.Kind != core.KindDiscover {
		t.Errorf("seed Kind = %q, want %q", job.Kind, core.KindDiscover)
	}
	if job.ID == "" {
		t.Error("seed has no deterministic ID")
	}
}

func TestName_isTheRegistryKey(t *testing.T) {
	t.Parallel()
	if got := municipal.New(municipal.Config{}).Name(); got != "municipal.socrata" {
		t.Errorf("Name() = %q, want %q", got, "municipal.socrata")
	}
}

func TestDiscover_firstRunStartsAtBackfill(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, _, _, _, _ := newDeps()

	res, err := c.Handle(context.Background(), discoverJob(t, c), deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(res.NextJobs) != len(municipal.Catalog) {
		t.Fatalf("discover enqueued %d jobs, want one per catalog entry (%d)",
			len(res.NextJobs), len(municipal.Catalog))
	}
	job := res.NextJobs[0]
	if job.Kind != core.KindFetch {
		t.Errorf("Kind = %q, want fetch", job.Kind)
	}
	want := map[string]string{
		municipal.ParamDataset: austinKey,
		municipal.ParamSince:   municipal.DefaultBackfillStart,
		municipal.ParamOffset:  "0",
		municipal.ParamLimit:   "2",
	}
	for k, v := range want {
		if got := job.Params[k]; got != v {
			t.Errorf("param %s = %q, want %q", k, got, v)
		}
	}
}

func TestDiscover_resumesFromCheckpoint(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-"})
	deps, _, _, state, _ := newDeps()

	s := &municipal.CheckpointState{Version: 1, Datasets: map[string]municipal.Checkpoint{}}
	s.Set(municipal.Checkpoint{Dataset: austinKey, LastApplied: "2026-08-03T00:00:00.000"})
	b, err := s.Encode()
	if err != nil {
		t.Fatalf("encode state: %v", err)
	}
	if err := state.PutCheckpoint(context.Background(), municipal.SocrataName, b); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	res, err := c.Handle(context.Background(), discoverJob(t, c), deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if got := res.NextJobs[0].Params[municipal.ParamSince]; got != "2026-08-03T00:00:00.000" {
		t.Errorf("since = %q, want the checkpoint cursor; a sweep from the backfill start would "+
			"re-fetch two years on every run", got)
	}
}

func TestDiscover_unknownDatasetFilterIsAnError(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-"})
	deps, _, _, _, _ := newDeps()
	_, err := c.Handle(context.Background(), core.Job{
		Source: municipal.SocrataName,
		Kind:   core.KindDiscover,
		Params: map[string]string{municipal.ParamDataset: "example.com/zzzz-zzzz"},
	}, deps)
	if err == nil {
		t.Fatal("discover with an unknown dataset filter succeeded silently")
	}
}

// fetchJobFor builds the page-0 fetch job discover would emit.
func fetchJobFor(since string, offset, limit int) core.Job {
	return core.Job{
		Source: municipal.SocrataName,
		Kind:   core.KindFetch,
		Params: map[string]string{
			municipal.ParamDataset: austinKey,
			municipal.ParamSince:   since,
			municipal.ParamOffset:  itoa(offset),
			municipal.ParamLimit:   itoa(limit),
		},
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func TestFetch_fullPageStoresArtifactAndChains(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, store, http, _, _ := newDeps()
	since := municipal.DefaultBackfillStart
	http.serve(municipal.QueryURL(municipal.Austin, since, 2, 0), readFixture(t, "austin_page0.json"))

	res, err := c.Handle(context.Background(), fetchJobFor(since, 0, 2), deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(res.ArtifactKeys) != 1 {
		t.Fatalf("ArtifactKeys = %v, want exactly one", res.ArtifactKeys)
	}
	key := res.ArtifactKeys[0]
	if !strings.HasPrefix(key, "raw/municipal/permits_commercial/2026/08/08/") {
		t.Errorf("artifact key %q does not follow the raw/{source}/{dataset}/{date} layout", key)
	}
	meta, err := store.Meta(context.Background(), key)
	if err != nil {
		t.Fatalf("artifact meta: %v", err)
	}
	if meta[municipal.MetaSourceURL] == "" || meta[municipal.MetaFetchedAt] == "" ||
		meta[municipal.MetaDataset] != austinKey || meta[municipal.MetaSince] != since {
		t.Errorf("artifact metadata incomplete: %v", meta)
	}

	if len(res.NextJobs) != 2 {
		t.Fatalf("NextJobs = %d, want parse + next fetch on a full page", len(res.NextJobs))
	}
	parse, next := res.NextJobs[0], res.NextJobs[1]
	if parse.Kind != core.KindParse || parse.Params[municipal.ParamArtifactKey] != key {
		t.Errorf("first follow-on = %+v, want a parse of %s", parse, key)
	}
	if next.Kind != core.KindFetch || next.Params[municipal.ParamOffset] != "2" {
		t.Errorf("second follow-on = %+v, want a fetch at offset 2", next)
	}
	if next.Params[municipal.ParamSince] != since {
		t.Errorf("next page since = %q, want %q: the window must stay fixed for a whole sweep",
			next.Params[municipal.ParamSince], since)
	}
}

func TestFetch_shortPageEndsTheSweep(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, _, http, _, _ := newDeps()
	since := municipal.DefaultBackfillStart
	http.serve(municipal.QueryURL(municipal.Austin, since, 2, 2), readFixture(t, "austin_page1.json"))

	res, err := c.Handle(context.Background(), fetchJobFor(since, 2, 2), deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(res.NextJobs) != 1 || res.NextJobs[0].Kind != core.KindParse {
		t.Errorf("NextJobs = %+v, want only the parse job after a short page", res.NextJobs)
	}
}

func TestFetch_emptyPageIsANoOp(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, store, http, _, _ := newDeps()
	since := municipal.DefaultBackfillStart
	http.serve(municipal.QueryURL(municipal.Austin, since, 2, 0), []byte("[]"))

	res, err := c.Handle(context.Background(), fetchJobFor(since, 0, 2), deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !res.NotModified || len(res.NextJobs) != 0 || len(res.ArtifactKeys) != 0 {
		t.Errorf("empty page result = %+v, want a visible no-op with nothing stored or enqueued", res)
	}
	keys, _ := store.List(context.Background(), "raw/")
	if len(keys) != 0 {
		t.Errorf("empty page stored artifacts: %v", keys)
	}
}

func TestFetch_refetchOfIdenticalBytesIsNotModified(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, _, http, _, _ := newDeps()
	since := municipal.DefaultBackfillStart
	http.serve(municipal.QueryURL(municipal.Austin, since, 2, 0), readFixture(t, "austin_page0.json"))

	first, err := c.Handle(context.Background(), fetchJobFor(since, 0, 2), deps)
	if err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	second, err := c.Handle(context.Background(), fetchJobFor(since, 0, 2), deps)
	if err != nil {
		t.Fatalf("second fetch: %v", err)
	}
	if !second.NotModified {
		t.Error("second fetch of identical bytes did not report NotModified")
	}
	if !slices.Equal(first.ArtifactKeys, second.ArtifactKeys) {
		t.Errorf("artifact keys diverged across identical fetches: %v vs %v",
			first.ArtifactKeys, second.ArtifactKeys)
	}
}

func TestFetch_socrataErrorObjectFailsTheFetchNotTheParse(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, _, http, _, _ := newDeps()
	since := municipal.DefaultBackfillStart
	// A SoQL error is a 200 with a JSON object body, observed live for a bad
	// column name. It must fail now, not when a parse job reads it back.
	http.serve(municipal.QueryURL(municipal.Austin, since, 2, 0),
		[]byte(`{"message":"Query coordinator error","errorCode":"query.soql.no-such-column"}`))

	if _, err := c.Handle(context.Background(), fetchJobFor(since, 0, 2), deps); err == nil {
		t.Fatal("an error-object body was stored as a page")
	}
}

func TestFetch_httpErrorStatusIsAnError(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, _, _, _, _ := newDeps() // nothing scripted → 404
	if _, err := c.Handle(context.Background(), fetchJobFor(municipal.DefaultBackfillStart, 0, 2), deps); err == nil {
		t.Fatal("a 404 fetch succeeded")
	}
}

func TestFetch_sinceParamCannotSmuggleSoQL(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, _, _, _, _ := newDeps()
	job := fetchJobFor("2024-01-01T00:00:00.000' OR '1'='1", 0, 2)
	if _, err := c.Handle(context.Background(), job, deps); err == nil {
		t.Fatal("a since literal that is not a floating timestamp was interpolated into $where")
	}
}

func TestFetch_appTokenHeader(t *testing.T) {
	// Not parallel: exercises the EnvAppToken fallback via t.Setenv.
	t.Setenv(municipal.EnvAppToken, "")

	deps, _, http, _, _ := newDeps()
	since := municipal.DefaultBackfillStart
	url := municipal.QueryURL(municipal.Austin, since, 2, 0)
	http.serve(url, readFixture(t, "austin_page1.json"))

	withToken := municipal.New(municipal.Config{AppToken: "sekret", PageLimit: 2})
	if _, err := withToken.Handle(context.Background(), fetchJobFor(since, 0, 2), deps); err != nil {
		t.Fatalf("fetch with token: %v", err)
	}
	if got := http.lastRequest().Headers["X-App-Token"]; got != "sekret" {
		t.Errorf("X-App-Token = %q, want the configured token", got)
	}

	withoutToken := municipal.New(municipal.Config{PageLimit: 2})
	if _, err := withoutToken.Handle(context.Background(), fetchJobFor(since, 0, 2), deps); err != nil {
		t.Fatalf("fetch without token: %v", err)
	}
	if _, present := http.lastRequest().Headers["X-App-Token"]; present {
		t.Error("an empty token was sent as a header")
	}

	t.Setenv(municipal.EnvAppToken, "from-env")
	fromEnv := municipal.New(municipal.Config{PageLimit: 2})
	if _, err := fromEnv.Handle(context.Background(), fetchJobFor(since, 0, 2), deps); err != nil {
		t.Fatalf("fetch with env token: %v", err)
	}
	if got := http.lastRequest().Headers["X-App-Token"]; got != "from-env" {
		t.Errorf("X-App-Token = %q, want the env fallback", got)
	}
}

func TestHandle_unsupportedKind(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-"})
	deps, _, _, _, _ := newDeps()
	if _, err := c.Handle(context.Background(), core.Job{Kind: "explode"}, deps); err == nil {
		t.Fatal("unsupported job kind succeeded")
	}
}

// runPage drives fetch → parse for one scripted page and returns the parse
// result.
func runPage(t *testing.T, c *municipal.Crawler, deps core.Deps, http *stubHTTP,
	fixture string, offset, limit int) core.Result {
	t.Helper()
	since := municipal.DefaultBackfillStart
	http.serve(municipal.QueryURL(municipal.Austin, since, limit, offset), readFixture(t, fixture))
	fres, err := c.Handle(context.Background(), fetchJobFor(since, offset, limit), deps)
	if err != nil {
		t.Fatalf("fetch %s: %v", fixture, err)
	}
	if len(fres.NextJobs) == 0 || fres.NextJobs[0].Kind != core.KindParse {
		t.Fatalf("fetch %s produced no parse job: %+v", fixture, fres.NextJobs)
	}
	pres, err := c.Handle(context.Background(), fres.NextJobs[0], deps)
	if err != nil {
		t.Fatalf("parse %s: %v", fixture, err)
	}
	return pres
}

// remarshal round-trips a payload read back from a batch into its typed form.
func remarshal(t *testing.T, src any, dst any) {
	t.Helper()
	b, err := json.Marshal(src)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
}

func TestParse_fixtureEmitsMappedRecords(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, store, http, _, _ := newDeps()

	res := runPage(t, c, deps, http, "austin_page0.json", 0, 2)
	if res.RecordCount != 2 {
		t.Fatalf("RecordCount = %d, want 2", res.RecordCount)
	}

	envs := store.recordsUnder(t, "records/municipal/permits_commercial/")
	if len(envs) != 2 {
		t.Fatalf("stored envelopes = %d, want 2", len(envs))
	}

	env := envs[0]
	if env.Source != "municipal" || env.Dataset != municipal.DatasetPermitsCommercial {
		t.Errorf("envelope (source, dataset) = (%q, %q)", env.Source, env.Dataset)
	}
	wantID := records.RecordID("municipal", municipal.DatasetPermitsCommercial,
		municipal.Austin.Host, municipal.Austin.DatasetID, "2026-099917 BP")
	if env.RecordID != wantID {
		t.Errorf("RecordID = %s, want the deterministic (host, dataset id, permit number) hash %s",
			env.RecordID, wantID)
	}
	if env.SourceURL == "" || env.ArtifactKey == "" || env.FetchedAt.IsZero() {
		t.Errorf("provenance incomplete: %+v", env)
	}
	if env.ObservedAt.IsZero() {
		t.Error("ObservedAt is zero; the applied date should have populated it")
	}

	var p municipal.Permit
	remarshal(t, env.Payload, &p)
	if p.PermitNumber != "2026-099917 BP" || p.City != "Austin" ||
		p.Host != municipal.Austin.Host || p.DatasetID != municipal.Austin.DatasetID {
		t.Errorf("identity fields wrong: %+v", p)
	}
	if p.AppliedDate != "2026-08-03" || p.IssueDate != "2026-08-03" {
		t.Errorf("dates = (%q, %q), want 2026-08-03 both", p.AppliedDate, p.IssueDate)
	}
	if p.PermitClassMapped != "Commercial" || p.WorkClass != "Interior Demo Non-Structural" {
		t.Errorf("class fields wrong: %+v", p)
	}
	if !p.HasCoordinates() || p.Latitude < 30.40 || p.Latitude > 30.41 {
		t.Errorf("coordinates = (%v, %v), want the row's ~(30.409, -97.657)", p.Latitude, p.Longitude)
	}
	if p.TotalValuation == nil || *p.TotalValuation != 0 {
		t.Errorf("TotalValuation = %v, want a reported zero (distinct from missing)", p.TotalValuation)
	}
	if p.Link == "" || !strings.Contains(p.Link, "abc.austintexas.gov") {
		t.Errorf("Link = %q, want the unwrapped url column", p.Link)
	}
	if p.ContractorCompany != "Austin Commercial, LP" {
		t.Errorf("ContractorCompany = %q", p.ContractorCompany)
	}
	if p.Energy.Relevant() {
		t.Errorf("an interior demo was energy-tagged: %+v", p.Energy)
	}
	if _, leaked := p.Raw[":@computed_region_8spj_utxs"]; leaked {
		t.Error("Socrata computed-region column leaked into Raw; content hashes would churn on portal edits")
	}
	if p.Raw["permit_number"] != "2026-099917 BP" {
		t.Errorf("Raw did not carry the source row: %v", p.Raw["permit_number"])
	}
	if p.Raw["link"] == "" {
		t.Error("Raw dropped the link url")
	}

	// The MP row omits total_job_valuation entirely — Socrata drops null
	// keys — and that must decode as missing, not zero.
	var p1 municipal.Permit
	remarshal(t, envs[1].Payload, &p1)
	if p1.PermitNumber != "2026-099938 MP" {
		t.Fatalf("second permit = %q, want 2026-099938 MP", p1.PermitNumber)
	}
	if p1.TotalValuation != nil {
		t.Errorf("absent valuation decoded as %v, want nil", *p1.TotalValuation)
	}
}

func TestParse_energyRowIsTagged(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, store, http, _, _ := newDeps()

	res := runPage(t, c, deps, http, "austin_page1.json", 0, 2)
	if res.RecordCount != 1 {
		t.Fatalf("RecordCount = %d, want 1", res.RecordCount)
	}
	envs := store.recordsUnder(t, "records/municipal/permits_commercial/")
	var p municipal.Permit
	remarshal(t, envs[0].Payload, &p)
	if p.PermitNumber != "2026-086704 BP" {
		t.Fatalf("permit = %q", p.PermitNumber)
	}
	if !slices.Contains(p.Energy.Tags, municipal.TagGenerator) {
		t.Errorf("Energy.Tags = %q, want %q present: this row is the live generator permit",
			p.Energy.Tags, municipal.TagGenerator)
	}
	if p.HasCoordinates() {
		t.Errorf("row has no coordinates in the source, got (%v, %v)", p.Latitude, p.Longitude)
	}
	if !strings.Contains(res.Notes, "1 energy-tagged") {
		t.Errorf("Notes = %q, want the tagged count surfaced", res.Notes)
	}
}

func TestParse_replayIsIdempotent(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, store, http, _, _ := newDeps()
	since := municipal.DefaultBackfillStart
	http.serve(municipal.QueryURL(municipal.Austin, since, 2, 0), readFixture(t, "austin_page0.json"))

	fres, err := c.Handle(context.Background(), fetchJobFor(since, 0, 2), deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	parseJob := fres.NextJobs[0]

	first, err := c.Handle(context.Background(), parseJob, deps)
	if err != nil {
		t.Fatalf("first parse: %v", err)
	}
	firstEnvs := store.recordsUnder(t, "records/")

	second, err := c.Handle(context.Background(), parseJob, deps)
	if err != nil {
		t.Fatalf("second parse: %v", err)
	}
	secondEnvs := store.recordsUnder(t, "records/")

	if !slices.Equal(first.RecordKeys, second.RecordKeys) {
		t.Errorf("record keys diverged across a replay: %v vs %v — the replay orphaned a part",
			first.RecordKeys, second.RecordKeys)
	}
	if len(firstEnvs) != len(secondEnvs) {
		t.Fatalf("replay changed the record count: %d vs %d", len(firstEnvs), len(secondEnvs))
	}
	for i := range firstEnvs {
		if firstEnvs[i].RecordID != secondEnvs[i].RecordID ||
			firstEnvs[i].ContentHash != secondEnvs[i].ContentHash {
			t.Errorf("record %d not stable across replay: (%s, %s) vs (%s, %s)", i,
				firstEnvs[i].RecordID, firstEnvs[i].ContentHash,
				secondEnvs[i].RecordID, secondEnvs[i].ContentHash)
		}
	}
}

func TestParse_advancesCheckpointMonotonically(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-", PageLimit: 2})
	deps, _, http, state, _ := newDeps()

	// Page 0 carries the later applieddate (2026-08-03); page 1 the earlier
	// (2026-07-02). Parsing them in that order simulates the out-of-order
	// completion queue fan-out allows.
	runPage(t, c, deps, http, "austin_page0.json", 0, 2)
	raw, err := state.GetCheckpoint(context.Background(), municipal.SocrataName)
	if err != nil {
		t.Fatalf("get checkpoint: %v", err)
	}
	s, err := municipal.LoadCheckpointState(raw)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if got := s.Get(austinKey).LastApplied; got != "2026-08-03T00:00:00.000" {
		t.Fatalf("cursor after page 0 = %q, want 2026-08-03T00:00:00.000", got)
	}

	runPage(t, c, deps, http, "austin_page1.json", 2, 2)
	raw, _ = state.GetCheckpoint(context.Background(), municipal.SocrataName)
	s, err = municipal.LoadCheckpointState(raw)
	if err != nil {
		t.Fatalf("reload state: %v", err)
	}
	if got := s.Get(austinKey).LastApplied; got != "2026-08-03T00:00:00.000" {
		t.Errorf("cursor rewound to %q after an earlier page; the next sweep would re-open a "+
			"window already covered", got)
	}
}

func TestParse_rowWithoutPermitNumberIsSkippedLoudly(t *testing.T) {
	t.Parallel()
	c := municipal.New(municipal.Config{AppToken: "-"})
	deps, store, _, _, log := newDeps()

	key := "raw/municipal/permits_commercial/2026/08/08/deadbeef0000-austin-3syk-w9eu-o0000000.json"
	body := []byte(`[{"applieddate":"2026-08-03T00:00:00.000","description":"no key"}]`)
	meta := map[string]string{
		municipal.MetaSourceURL: "https://data.austintexas.gov/resource/3syk-w9eu.json",
		municipal.MetaFetchedAt: testTime.Format("2006-01-02T15:04:05Z07:00"),
	}
	if err := store.Put(context.Background(), key, strings.NewReader(""), nil); err != nil {
		t.Fatalf("prime store: %v", err)
	}
	if err := store.Put(context.Background(), key, readerOf(body), meta); err != nil {
		t.Fatalf("store artifact: %v", err)
	}

	res, err := c.Handle(context.Background(), core.Job{
		Source: municipal.SocrataName,
		Kind:   core.KindParse,
		Params: map[string]string{
			municipal.ParamDataset:     austinKey,
			municipal.ParamArtifactKey: key,
		},
	}, deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if res.RecordCount != 0 {
		t.Errorf("RecordCount = %d, want 0", res.RecordCount)
	}
	if !log.contains("permit number") {
		t.Error("skipping an unkeyable row was silent")
	}
}

func readerOf(b []byte) *strings.Reader { return strings.NewReader(string(b)) }
