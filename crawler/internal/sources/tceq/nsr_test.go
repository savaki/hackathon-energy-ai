package tceq_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/tceq"
)

func TestBuildForm_omitsEmptyNumericParams(t *testing.T) {
	t.Parallel()
	form := tceq.BuildForm(tceq.UnitElectricGenerating, testFrom, testTo, tceq.NSRConfig{})

	// The quirk this whole test file exists for: sending any of these as an
	// empty string fails the request with
	// "Invalid data '' for CFSQLTYPE CF_SQL_NUMERIC".
	for _, k := range tceq.OmittedNumericParams {
		if v, ok := form[k]; ok {
			t.Errorf("form contains numeric param %q (value %q); it must be omitted entirely", k, v)
		}
	}
	if len(tceq.OmittedNumericParams) != 5 {
		t.Errorf("OmittedNumericParams = %d entries, want 5", len(tceq.OmittedNumericParams))
	}
	for _, want := range []string{"proj_id", "tnrcc_region_cd", "account", "cn_ref_num_txt", "rn_ref_num_txt"} {
		if !slices.Contains(tceq.OmittedNumericParams, want) {
			t.Errorf("OmittedNumericParams missing %q", want)
		}
	}
}

func TestBuildForm_includesEmptyStringParams(t *testing.T) {
	t.Parallel()
	form := tceq.BuildForm(tceq.UnitElectricGenerating, testFrom, testTo, tceq.NSRConfig{})

	// These are empty but must be PRESENT — they are not numeric binds and the
	// handler expects them defined.
	for _, k := range []string{"loc_cnty_name", "addn_num_txt", "addn_id_typ_txt", "cn_issue_to_txt", "proj_typ_txt"} {
		v, ok := form[k]
		if !ok {
			t.Errorf("form is missing required empty-string param %q", k)
			continue
		}
		if v != "" {
			t.Errorf("form[%q] = %q, want empty", k, v)
		}
	}
}

func TestBuildForm_fieldsAndDateFormat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		key  string
		want string
	}{
		{"fuseaction", "fuseaction", "airpermits.validate_search_criteria"},
		{"request timeout", "RequestTimeout", "3000"},
		{"program", "program", "NSR"},
		{"output format is the pipe-delimited text export", "out_form", "text"},
		{"date option is received date", "date_option", "rcv_dt"},
		{"sort direction", "sort_dir", "desc"},
		{"order by", "order_by", "rcv_dt"},
		{"default project status", "proj_status_txt", "PENDING"},
		{"date from is MM/DD/YYYY", "date_range_from", "01/15/2026"},
		{"date to is MM/DD/YYYY", "date_range_to", "08/06/2026"},
	}
	form := tceq.BuildForm(tceq.UnitElectricGenerating, testFrom, testTo, tceq.NSRConfig{})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := form[tt.key]; got != tt.want {
				t.Errorf("form[%q] = %q, want %q", tt.key, got, tt.want)
			}
		})
	}
}

func TestBuildForm_unitIDFiltering(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		unitID   string
		wantUnit string
		wantSet  bool
	}{
		{"electric generating facilities", tceq.UnitElectricGenerating, "8340", true},
		{"natural gas EGUs", tceq.UnitNaturalGasEGU, "15627", true},
		{"engines and turbines", tceq.UnitEnginesAndTurbines, "7644", true},
		{"empty unit drops the filter entirely", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			form := tceq.BuildForm(tt.unitID, testFrom, testTo, tceq.NSRConfig{})
			got, ok := form["unit_id"]
			if ok != tt.wantSet {
				t.Fatalf("unit_id present = %v, want %v", ok, tt.wantSet)
			}
			if got != tt.wantUnit {
				t.Errorf("unit_id = %q, want %q", got, tt.wantUnit)
			}
		})
	}
}

func TestBuildForm_projectStatusIsConfigurable(t *testing.T) {
	t.Parallel()
	form := tceq.BuildForm("8340", testFrom, testTo, tceq.NSRConfig{ProjectStatus: "ISSUED"})
	if got := form["proj_status_txt"]; got != "ISSUED" {
		t.Errorf("proj_status_txt = %q, want ISSUED", got)
	}
}

func TestNSRCrawler_fetchWithoutOverride_refusesOnRobots(t *testing.T) {
	t.Parallel()
	var called bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := tceq.NewNSR(tceq.NSRConfig{Endpoint: srv.URL})
	if !c.RobotsRestricted() {
		t.Error("RobotsRestricted() = false; www2.tceq.texas.gov is Disallow: / for every agent")
	}
	_, err := c.Handle(context.Background(), core.Job{
		Source: tceq.NSRName, Kind: core.KindFetch,
		Params: map[string]string{tceq.ParamUnitID: "8340"},
	}, testDeps(t, nil))

	if !errors.Is(err, tceq.ErrRobotsRestricted) {
		t.Fatalf("err = %v, want ErrRobotsRestricted", err)
	}
	if called {
		t.Error("a request was made despite the robots refusal")
	}
	if !strings.Contains(err.Error(), "AllowRobotsDisallowed") {
		t.Errorf("error does not tell the operator how to override: %v", err)
	}
}

func TestNSRCrawler_fetchWithOverride_setsAllowRobotsDisallowed(t *testing.T) {
	t.Parallel()
	fx := readFixture(t, "nsr_unit8340.txt")
	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = r.PostForm
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(fx)
	}))
	defer srv.Close()

	deps := testDeps(t, nil)
	rec := &recordingHTTP{inner: deps.HTTP}
	deps.HTTP = rec

	c := tceq.NewNSR(tceq.NSRConfig{Endpoint: srv.URL, AllowRobotsDisallowed: true})
	res, err := c.Handle(context.Background(), core.Job{
		Source: tceq.NSRName, Kind: core.KindFetch,
		Params: map[string]string{tceq.ParamUnitID: "8340", tceq.ParamFrom: "01/15/2026", tceq.ParamTo: "08/06/2026"},
	}, deps)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(rec.reqs) != 1 {
		t.Fatalf("made %d requests, want 1", len(rec.reqs))
	}
	if !rec.reqs[0].AllowRobotsDisallowed {
		t.Error("AllowRobotsDisallowed was not set on the request")
	}
	// The quirk, verified end to end through the real request encoding.
	for _, k := range tceq.OmittedNumericParams {
		if _, ok := gotForm[k]; ok {
			t.Errorf("posted body contains numeric param %q", k)
		}
	}
	if got := gotForm.Get("unit_id"); got != "8340" {
		t.Errorf("posted unit_id = %q, want 8340", got)
	}
	if len(res.ArtifactKeys) != 1 {
		t.Fatalf("ArtifactKeys = %v, want one key", res.ArtifactKeys)
	}
	if !strings.HasPrefix(res.ArtifactKeys[0], "raw/tceq/nsr_application/") {
		t.Errorf("artifact key %q does not follow the architecture layout", res.ArtifactKeys[0])
	}
	if len(res.NextJobs) != 1 || res.NextJobs[0].Kind != core.KindParse {
		t.Errorf("NextJobs = %+v, want one parse job", res.NextJobs)
	}
}

func TestNSRCrawler_coldFusionErrorPage_isDetected(t *testing.T) {
	t.Parallel()
	fx := readFixture(t, "nsr_cfsqltype_error.html")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// ColdFusion serves its error page with HTTP 200. The status code is
		// no help at all; the body is the only signal.
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(fx)
	}))
	defer srv.Close()

	c := tceq.NewNSR(tceq.NSRConfig{Endpoint: srv.URL, AllowRobotsDisallowed: true})
	_, err := c.Handle(context.Background(), core.Job{
		Source: tceq.NSRName, Kind: core.KindFetch,
		Params: map[string]string{tceq.ParamUnitID: "8340", tceq.ParamTo: "08/06/2026"},
	}, testDeps(t, nil))

	if !errors.Is(err, tceq.ErrColdFusion) {
		t.Fatalf("err = %v, want ErrColdFusion", err)
	}
	var cf *tceq.CFError
	if !errors.As(err, &cf) {
		t.Fatalf("err is not a *CFError: %v", err)
	}
	if !cf.EmptyNumeric {
		t.Error("EmptyNumeric = false; the fixture carries the CFSQLTYPE signature")
	}
	if !strings.Contains(cf.Error(), "must be omitted entirely") {
		t.Errorf("error does not explain the fix: %v", cf)
	}
}

func TestNSRCrawler_discoverFansOutOneJobPerUnitID(t *testing.T) {
	t.Parallel()
	c := tceq.NewNSR(tceq.NSRConfig{
		UnitIDs: []string{tceq.UnitElectricGenerating, tceq.UnitNaturalGasEGU, tceq.UnitEnginesAndTurbines},
	})
	res, err := c.Handle(context.Background(), core.Job{Source: tceq.NSRName, Kind: core.KindDiscover},
		testDeps(t, nil))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(res.NextJobs) != 3 {
		t.Fatalf("NextJobs = %d, want 3", len(res.NextJobs))
	}
	seen := map[string]bool{}
	for _, j := range res.NextJobs {
		if j.Kind != core.KindFetch {
			t.Errorf("job kind = %q, want fetch", j.Kind)
		}
		seen[j.Params[tceq.ParamUnitID]] = true
	}
	for _, want := range []string{"8340", "15627", "7644"} {
		if !seen[want] {
			t.Errorf("no fetch job for unit_id %s", want)
		}
	}
}

func TestNSRCrawler_defaultsToElectricGenerating(t *testing.T) {
	t.Parallel()
	c := tceq.NewNSR(tceq.NSRConfig{})
	got := c.Config().UnitIDs
	if len(got) != 1 || got[0] != tceq.UnitElectricGenerating {
		t.Errorf("default UnitIDs = %v, want [%s]", got, tceq.UnitElectricGenerating)
	}
}

func TestNSRCrawler_nameAndSeeds(t *testing.T) {
	t.Parallel()
	c := tceq.NewNSR(tceq.NSRConfig{})
	if c.Name() != "tceq.nsr" {
		t.Errorf("Name() = %q, want tceq.nsr", c.Name())
	}
	seeds := c.Seeds()
	if len(seeds) != 1 || seeds[0].Kind != core.KindDiscover || seeds[0].Source != tceq.NSRName {
		t.Errorf("Seeds() = %+v, want one discover job", seeds)
	}
}

func TestNSRCrawler_unsupportedJobKind(t *testing.T) {
	t.Parallel()
	c := tceq.NewNSR(tceq.NSRConfig{})
	_, err := c.Handle(context.Background(), core.Job{Kind: core.JobKind("nonsense")}, testDeps(t, nil))
	if err == nil || !strings.Contains(err.Error(), "unsupported job kind") {
		t.Errorf("err = %v, want an unsupported-kind error", err)
	}
}

func TestNSRCrawler_badDateParams(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		kind   core.JobKind
		params map[string]string
	}{
		{"discover from", core.KindDiscover, map[string]string{tceq.ParamFrom: "not-a-date"}},
		{"discover to", core.KindDiscover, map[string]string{tceq.ParamTo: "2026-08-06"}},
		{"fetch from", core.KindFetch, map[string]string{tceq.ParamFrom: "13/45/2026", tceq.ParamTo: "08/06/2026"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := tceq.NewNSR(tceq.NSRConfig{AllowRobotsDisallowed: true})
			_, err := c.Handle(context.Background(), core.Job{Kind: tt.kind, Params: tt.params}, testDeps(t, nil))
			if err == nil {
				t.Fatal("want an error for a malformed date param")
			}
		})
	}
}

func TestNSRCrawler_fetchRejectsInvertedWindow(t *testing.T) {
	t.Parallel()
	c := tceq.NewNSR(tceq.NSRConfig{AllowRobotsDisallowed: true})
	_, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindFetch,
		Params: map[string]string{tceq.ParamFrom: "08/06/2026", tceq.ParamTo: "01/15/2026"},
	}, testDeps(t, nil))
	if err == nil || !strings.Contains(err.Error(), "is after") {
		t.Errorf("err = %v, want a window-order error", err)
	}
}

// recordingHTTP wraps a core.HTTPClient and records the requests made through
// it, so a test can assert on flags the server never sees.
type recordingHTTP struct {
	inner core.HTTPClient
	reqs  []core.Request
}

func (r *recordingHTTP) Do(ctx context.Context, req core.Request) (*core.Response, error) {
	r.reqs = append(r.reqs, req)
	return r.inner.Do(ctx, req)
}

var (
	testFrom = time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	testTo   = time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC)
)

// readFixture loads a file from testdata.
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}
