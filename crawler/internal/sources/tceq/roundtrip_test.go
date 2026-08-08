package tceq_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/tceq"
)

// TestNSR_fetchThenParseRoundTrip exercises the queue boundary: a fetch stores
// bytes and enqueues a parse job, and that job must be able to reconstruct
// provenance from its params and the artifact metadata alone. This is the path
// a Lambda actually takes, and the one where a lost SourceURL shows up as an
// unshippable record days later.
func TestNSR_fetchThenParseRoundTrip(t *testing.T) {
	t.Parallel()
	fx := readFixture(t, "nsr_unit8340.txt")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(fx)
	}))
	defer srv.Close()

	store := newMemStore()
	deps := testDeps(t, store)
	c := tceq.NewNSR(tceq.NSRConfig{Endpoint: srv.URL, AllowRobotsDisallowed: true})

	fetchRes, err := c.Handle(context.Background(), core.Job{
		Source: tceq.NSRName, Kind: core.KindFetch,
		Params: map[string]string{tceq.ParamUnitID: "8340", tceq.ParamTo: "08/06/2026"},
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
		t.Fatal("fetch enqueued no parse job")
	}

	parseRes, err := c.Handle(context.Background(), parseJob, deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parseRes.RecordCount < 5 {
		t.Errorf("RecordCount = %d, want the fixture's rows", parseRes.RecordCount)
	}

	for _, e := range store.recordsUnder(t, "records/tceq/nsr_application/") {
		if e.SourceURL == "" {
			t.Error("SourceURL lost across the queue boundary")
		}
		if e.FetchedAt.IsZero() {
			t.Error("FetchedAt lost across the queue boundary")
		}
		if e.ArtifactKey == "" {
			t.Error("ArtifactKey lost; the parse would not be replayable")
		}
		var a tceq.NSRApplication
		remarshal(t, e.Payload, &a)
		if a.UnitID != "8340" {
			t.Errorf("UnitID = %q, want the unit_id the fetch queried under", a.UnitID)
		}
	}
}

// TestNSR_parseRecoversProvenanceFromArtifactMetadataAlone strips the params a
// re-driven job might lose, leaving only what Put wrote.
func TestNSR_parseRecoversProvenanceFromArtifactMetadataAlone(t *testing.T) {
	t.Parallel()
	fx := readFixture(t, "nsr_unit8340.txt")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fx)
	}))
	defer srv.Close()

	store := newMemStore()
	deps := testDeps(t, store)
	c := tceq.NewNSR(tceq.NSRConfig{Endpoint: srv.URL, AllowRobotsDisallowed: true})

	fetchRes, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch, Params: map[string]string{tceq.ParamUnitID: "8340", tceq.ParamTo: "08/06/2026"},
	}, deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}

	// Only the artifact key survives.
	minimal := core.Job{Kind: core.KindParse, Params: map[string]string{
		tceq.ParamArtifactKey: fetchRes.ArtifactKeys[0],
	}}
	res, err := c.Handle(context.Background(), minimal, deps)
	if err != nil {
		t.Fatalf("parse with metadata-only provenance: %v", err)
	}
	if res.RecordCount == 0 {
		t.Error("no records emitted")
	}
}

func TestNSR_parseMissingArtifactKey(t *testing.T) {
	t.Parallel()
	c := tceq.NewNSR(tceq.NSRConfig{})
	_, err := c.Handle(context.Background(), core.Job{Kind: core.KindParse}, testDeps(t, nil))
	if err == nil || !strings.Contains(err.Error(), tceq.ParamArtifactKey) {
		t.Errorf("err = %v, want a missing-artifact-key error", err)
	}
}

func TestNSR_parseMissingArtifact(t *testing.T) {
	t.Parallel()
	c := tceq.NewNSR(tceq.NSRConfig{})
	_, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindParse, Params: map[string]string{tceq.ParamArtifactKey: "raw/tceq/nope"},
	}, testDeps(t, nil))
	if err == nil {
		t.Error("want an error for an absent artifact")
	}
}

func TestNSR_parseArtifactWithoutProvenance(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		meta map[string]string
	}{
		{"no metadata at all", nil},
		{"only a source URL", map[string]string{tceq.MetaSourceURL: "https://example.test/x"}},
		{"only a fetch time", map[string]string{tceq.MetaFetchedAt: "2026-08-06T12:00:00Z"}},
		{"unparseable fetch time", map[string]string{
			tceq.MetaSourceURL: "https://example.test/x", tceq.MetaFetchedAt: "yesterday",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newMemStore()
			if err := store.Put(context.Background(), "raw/tceq/nsr_application/x.txt",
				strings.NewReader("Program Area|Permit Number\n"), tt.meta); err != nil {
				t.Fatalf("put: %v", err)
			}
			c := tceq.NewNSR(tceq.NSRConfig{})
			// A record that cannot name its provenance is not shippable, so
			// this must fail loudly at the artifact rather than emit records
			// records.Validate would reject one at a time.
			_, err := c.Handle(context.Background(), core.Job{
				Kind: core.KindParse, Params: map[string]string{tceq.ParamArtifactKey: "raw/tceq/nsr_application/x.txt"},
			}, testDeps(t, store))
			if err == nil {
				t.Fatal("want an error for an artifact with no usable provenance")
			}
		})
	}
}

func TestNSR_refetchOfIdenticalBytesIsANoOp(t *testing.T) {
	t.Parallel()
	fx := readFixture(t, "nsr_unit8340.txt")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fx)
	}))
	defer srv.Close()

	store := newMemStore()
	deps := testDeps(t, store)
	c := tceq.NewNSR(tceq.NSRConfig{Endpoint: srv.URL, AllowRobotsDisallowed: true})
	job := core.Job{Kind: core.KindFetch, Params: map[string]string{
		tceq.ParamUnitID: "8340", tceq.ParamTo: "08/06/2026",
	}}

	first, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	second, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("second fetch: %v", err)
	}

	// Content-addressed keys mean identical bytes land on the same key.
	if first.ArtifactKeys[0] != second.ArtifactKeys[0] {
		t.Errorf("keys differ across identical fetches: %s vs %s", first.ArtifactKeys[0], second.ArtifactKeys[0])
	}
	if !second.NotModified {
		t.Error("the second fetch did not report NotModified; a no-op must be visible, not silent")
	}
	keys, _ := store.List(context.Background(), "raw/tceq/nsr_application/")
	if len(keys) != 1 {
		t.Errorf("stored %d artifacts for identical bytes, want 1", len(keys))
	}
}

func TestNSR_nilLoggerIsSafe(t *testing.T) {
	t.Parallel()
	// The no-op logger exists so every call site can log unconditionally.
	deps := testDeps(t, nil)
	deps.Log = nil
	res, err := tceq.NewNSR(tceq.NSRConfig{}).Handle(context.Background(),
		core.Job{Kind: core.KindDiscover}, deps)
	if err != nil {
		t.Fatalf("Handle with a nil logger: %v", err)
	}
	if len(res.NextJobs) == 0 {
		t.Error("no jobs enqueued")
	}
}

func TestPermitSearch_defaultTokenSourceIsBuiltFromDeps(t *testing.T) {
	t.Parallel()
	// The production path: no SetTokenSource call, so the crawler must build a
	// token source out of the injected HTTP client and clock.
	srv := newPSServer(t, map[int][]byte{0: readFixture(t, "permitsearch_page1_last.json")})
	clk := newClock(testTime)
	c := tceq.NewPermitSearch(tceq.PermitSearchConfig{
		URL:   srv.URL + "/psp-webservices/v1/search/permitsWithPages",
		Token: tceq.TokenConfig{URL: srv.URL + "/psp-webservices/v1/token"},
	})
	if _, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindFetch, Params: map[string]string{tceq.ParamPage: "0"},
	}, psDeps(t, clk, nil, nil)); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if srv.tokensIssued.Load() != 1 {
		t.Errorf("tokens issued = %d, want 1 from the lazily built source", srv.tokensIssued.Load())
	}
}

func TestPermitSearch_nilHTTPClient(t *testing.T) {
	t.Parallel()
	deps := psDeps(t, newClock(testTime), nil, nil)
	deps.HTTP = nil
	_, err := tceq.NewPermitSearch(tceq.PermitSearchConfig{}).Handle(context.Background(),
		core.Job{Kind: core.KindFetch}, deps)
	if err == nil || !strings.Contains(err.Error(), "HTTP client") {
		t.Errorf("err = %v, want a nil-client error", err)
	}
}

func TestPermitSearch_badPageParam(t *testing.T) {
	t.Parallel()
	for _, kind := range []core.JobKind{core.KindDiscover, core.KindFetch} {
		for _, page := range []string{"-1", "abc"} {
			_, err := tceq.NewPermitSearch(tceq.PermitSearchConfig{}).Handle(context.Background(),
				core.Job{Kind: kind, Params: map[string]string{tceq.ParamPage: page}},
				psDeps(t, newClock(testTime), nil, nil))
			if err == nil {
				t.Errorf("%s with page=%q: want an error", kind, page)
			}
		}
	}
}

func TestPermitSearch_unsupportedJobKind(t *testing.T) {
	t.Parallel()
	_, err := tceq.NewPermitSearch(tceq.PermitSearchConfig{}).Handle(context.Background(),
		core.Job{Kind: core.JobKind("nonsense")}, psDeps(t, newClock(testTime), nil, nil))
	if err == nil || !strings.Contains(err.Error(), "unsupported job kind") {
		t.Errorf("err = %v", err)
	}
}

func TestSchemaDriftError_messageNamesMissingAndUnexpected(t *testing.T) {
	t.Parallel()
	e := &tceq.SchemaDriftError{
		Dataset:    "permit_search",
		Missing:    []string{"reRegNumber", "aiLatDecCoord"},
		Unexpected: []string{"reRegNum"},
	}
	msg := e.Error()
	for _, want := range []string{"permit_search", "reRegNumber", "aiLatDecCoord", "reRegNum", "missing", "unexpected"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q does not mention %q", msg, want)
		}
	}
	if !errors.Is(e, tceq.ErrSchemaDrift) {
		t.Error("SchemaDriftError does not match ErrSchemaDrift")
	}
}

func TestCFError_message(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		emptyNumeric bool
		wantHint     bool
	}{
		{"CFSQLTYPE signature explains the fix", true, true},
		{"a generic ColdFusion error does not guess", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := &tceq.CFError{URL: "https://example.test/x", Snippet: "boom", EmptyNumeric: tt.emptyNumeric}
			got := strings.Contains(e.Error(), "must be omitted entirely")
			if got != tt.wantHint {
				t.Errorf("hint present = %v, want %v (%q)", got, tt.wantHint, e.Error())
			}
			if !errors.Is(e, tceq.ErrColdFusion) {
				t.Error("CFError does not match ErrColdFusion")
			}
		})
	}
}

func TestConfigDefaults_areIndependentOfCallerSlices(t *testing.T) {
	t.Parallel()
	// A caller mutating its slice after construction must not change the
	// crawler's behaviour.
	units := []string{"8340"}
	c := tceq.NewNSR(tceq.NSRConfig{UnitIDs: units})
	units[0] = "9999"
	if got := c.Config().UnitIDs[0]; got != "8340" {
		t.Errorf("UnitIDs[0] = %q; the config did not copy the caller's slice", got)
	}

	statuses := []string{"NEW APPLICATION"}
	p := tceq.NewPermitSearch(tceq.PermitSearchConfig{PermitStatus: statuses})
	statuses[0] = "MUTATED"
	if got := p.Config().PermitStatus[0]; got != "NEW APPLICATION" {
		t.Errorf("PermitStatus[0] = %q; the config did not copy the caller's slice", got)
	}
}

var _ = time.Second

func TestParse_nilLoggerAbsorbsWarnings(t *testing.T) {
	t.Parallel()
	// The fixture's ragged row and zero opCn coverage both log. With a nil
	// logger those calls must be absorbed, not panic — that is the whole point
	// of the no-op logger.
	if _, err := tceq.ParseNSR(context.Background(), readFixture(t, "nsr_unit8340.txt"),
		tceq.NSRParseOptions{
			Store: newMemStore(), Log: nil,
			SourceURL: "https://example.test/nsr", FetchedAt: testTime,
		}); err != nil {
		t.Fatalf("ParseNSR with a nil logger: %v", err)
	}
	if _, err := tceq.ParsePermitSearch(context.Background(), readFixture(t, "permitsearch_page0.json"),
		tceq.PermitSearchParseOptions{
			Store: newMemStore(), Log: nil,
			SourceURL: "https://example.test/ps", FetchedAt: testTime,
		}); err != nil {
		t.Fatalf("ParsePermitSearch with a nil logger: %v", err)
	}
	if _, err := tceq.WriteLinked(context.Background(),
		tceq.Join([]tceq.NSRApplication{{PermitNumber: "P1"}}, nil),
		tceq.LinkOptions{Store: newMemStore(), Log: nil, SourceURL: "https://example.test/x", FetchedAt: testTime,
			ArtifactKey: "raw/tceq/nsr/2026/08/06/aaa111-nsr.txt"},
	); err != nil {
		t.Fatalf("WriteLinked with a nil logger: %v", err)
	}
}

func TestLogger_withReturnsAUsableLogger(t *testing.T) {
	t.Parallel()
	// core.Logger.With must never return nil, or a caller chaining it panics.
	deps := testDeps(t, nil)
	if got := deps.Log.With("k", "v"); got == nil {
		t.Fatal("With returned nil")
	}
}
