package rrc_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/rrc"
)

// goAnywhereServer emulates the verified GoAnywhere flow: a listing GET that
// sets JSESSIONID, a JSF postback that 302s to the download path, and the
// download itself, which requires the session cookie.
func goAnywhereServer(t *testing.T, listing, payload []byte) *httptest.Server {
	t.Helper()
	const session = "JSESSIONID=test-session-1"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /link/testshare", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "JSESSIONID", Value: "test-session-1", Path: "/"})
		w.Header().Set("Content-Type", "text/html;charset=UTF-8")
		_, _ = w.Write(listing)
	})
	mux.HandleFunc("POST /webclient/godrive/PublicGoDrive.xhtml", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Cookie"), session) {
			t.Errorf("postback without session cookie: %q", r.Header.Get("Cookie"))
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("postback form: %v", err)
		}
		if r.PostFormValue("fileList_SUBMIT") != "1" ||
			r.PostFormValue("javax.faces.ViewState") != "testViewState/abc123=" ||
			r.PostFormValue("fileTable:0:j_id_2f") != "fileTable:0:j_id_2f" {
			t.Errorf("postback form values = %v", r.PostForm)
		}
		http.Redirect(w, r, "/link/godrivedownload", http.StatusFound)
	})
	mux.HandleFunc("GET /link/godrivedownload", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Cookie"), session) {
			t.Errorf("download without session cookie: %q", r.Header.Get("Cookie"))
		}
		w.Header().Set("Content-Type", "application/force-download")
		_, _ = w.Write(payload)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// TestPermitsCrawler_endToEnd drives discover → fetch → parse against the
// emulated GoAnywhere flow, then replays every stage to prove idempotency.
func TestPermitsCrawler_endToEnd(t *testing.T) {
	ctx := context.Background()
	listing := loadFixture(t, "godrive_listing.html")
	payload := loadFixture(t, "daf420_sample.dat")
	ts := goAnywhereServer(t, listing, payload)

	store := newMemStore()
	state := newMemState()
	deps := testDeps(t, store, state)
	c := rrc.NewPermits(rrc.PermitsConfig{LinkURL: ts.URL + "/link/testshare"})

	seeds := c.Seeds()
	if len(seeds) != 1 || seeds[0].Kind != core.KindDiscover || seeds[0].Source != rrc.PermitsName {
		t.Fatalf("Seeds() = %+v", seeds)
	}

	// Discover: the listing's daf420.dat is newer than the (empty) checkpoint.
	res, err := c.Handle(ctx, seeds[0], deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(res.NextJobs) != 1 || res.NextJobs[0].Kind != core.KindFetch {
		t.Fatalf("discover next jobs = %+v", res.NextJobs)
	}
	fetchJob := res.NextJobs[0]
	if got := fetchJob.Params[rrc.ParamModified]; got != "2026-08-08T09:45:46Z" {
		t.Errorf("fetch job modified = %q", got)
	}

	// Fetch: downloads through the postback flow and stores verbatim.
	res, err = c.Handle(ctx, fetchJob, deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(res.ArtifactKeys) != 1 || len(res.NextJobs) != 1 || res.NextJobs[0].Kind != core.KindParse {
		t.Fatalf("fetch result = %+v", res)
	}
	artifactKey := res.ArtifactKeys[0]
	if !strings.HasPrefix(artifactKey, "raw/rrc/drilling_permits/") {
		t.Errorf("artifact key = %q", artifactKey)
	}
	stored, err := store.Get(ctx, artifactKey)
	if err != nil {
		t.Fatalf("stored artifact: %v", err)
	}
	_ = stored.Close()

	// Parse: three permits, provenance stamped, deterministic IDs.
	parseJob := res.NextJobs[0]
	res, err = c.Handle(ctx, parseJob, deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if res.RecordCount != 3 {
		t.Fatalf("RecordCount = %d, want 3", res.RecordCount)
	}
	envs := store.recordsUnder(t, "records/rrc/drilling_permits/")
	if len(envs) != 3 {
		t.Fatalf("stored records = %d, want 3", len(envs))
	}
	for _, e := range envs {
		if e.Source != rrc.Source || e.Dataset != rrc.DatasetDrillingPermits {
			t.Errorf("envelope source/dataset = %s/%s", e.Source, e.Dataset)
		}
		if e.SourceURL == "" || e.FetchedAt.IsZero() || e.ContentHash == "" || e.RecordID == "" {
			t.Errorf("envelope missing provenance: %+v", e)
		}
		if e.ArtifactKey != artifactKey {
			t.Errorf("envelope artifact key = %q, want %q", e.ArtifactKey, artifactKey)
		}
	}
	var gas rrc.DrillingPermit
	remarshal(t, envs[2].Payload, &gas)
	if gas.LeaseName != "STONEROLLER" || !gas.GasWell {
		t.Errorf("record 3 = %+v", gas)
	}
	if !envs[2].ObservedAt.Equal(gas.Issued) {
		t.Errorf("ObservedAt = %v, want issue date %v", envs[2].ObservedAt, gas.Issued)
	}

	// Idempotency 1: discovery is a no-op once the checkpoint matches the
	// listing timestamp.
	res, err = c.Handle(ctx, seeds[0], deps)
	if err != nil {
		t.Fatalf("re-discover: %v", err)
	}
	if !res.NotModified || len(res.NextJobs) != 0 {
		t.Errorf("re-discover = %+v, want NotModified with no jobs", res)
	}

	// Idempotency 2: re-fetch stores nothing new — same content-addressed key.
	res, err = c.Handle(ctx, fetchJob, deps)
	if err != nil {
		t.Fatalf("re-fetch: %v", err)
	}
	if !res.NotModified || len(res.ArtifactKeys) != 1 || res.ArtifactKeys[0] != artifactKey {
		t.Errorf("re-fetch = %+v", res)
	}

	// Idempotency 3: re-parse overwrites the same record objects in place.
	before := store.recordsUnder(t, "records/rrc/drilling_permits/")
	res, err = c.Handle(ctx, parseJob, deps)
	if err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	after := store.recordsUnder(t, "records/rrc/drilling_permits/")
	if len(after) != len(before) {
		t.Errorf("re-parse duplicated records: %d -> %d", len(before), len(after))
	}
	for i := range after {
		if after[i].RecordID != before[i].RecordID || after[i].ContentHash != before[i].ContentHash {
			t.Errorf("record %d changed across replay", i)
		}
	}

	// Force overrides the checkpoint short-circuit.
	force := seeds[0]
	force.Params = map[string]string{rrc.ParamForce: "true"}
	res, err = c.Handle(ctx, force, deps)
	if err != nil {
		t.Fatalf("forced discover: %v", err)
	}
	if res.NotModified || len(res.NextJobs) != 1 {
		t.Errorf("forced discover = %+v", res)
	}
}

// TestPermitsCrawler_fetchRefusesErrorPage: a download that returns HTML must
// not be stored under a .dat key.
func TestPermitsCrawler_fetchRefusesErrorPage(t *testing.T) {
	ctx := context.Background()
	listing := loadFixture(t, "godrive_listing.html")
	ts := goAnywhereServer(t, listing, []byte("<html>Session expired</html>"))

	deps := testDeps(t, nil, newMemState())
	c := rrc.NewPermits(rrc.PermitsConfig{LinkURL: ts.URL + "/link/testshare"})
	_, err := c.Handle(ctx, core.Job{
		Source: rrc.PermitsName,
		Kind:   core.KindFetch,
		Params: map[string]string{rrc.ParamLinkURL: ts.URL + "/link/testshare"},
	}, deps)
	if err == nil || !strings.Contains(err.Error(), "does not look like") {
		t.Fatalf("err = %v, want OGA049M sanity failure", err)
	}
}

// TestPermitsCrawler_parseWithoutArtifactFails names the missing param.
func TestPermitsCrawler_parseWithoutArtifactFails(t *testing.T) {
	deps := testDeps(t, nil, nil)
	c := rrc.NewPermits(rrc.PermitsConfig{})
	_, err := c.Handle(context.Background(), core.Job{Kind: core.KindParse, Source: rrc.PermitsName}, deps)
	if err == nil {
		t.Fatal("no error for parse job without artifact key")
	}
}
