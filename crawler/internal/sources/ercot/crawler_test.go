package ercot

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

func TestCrawler_NameAndSeeds(t *testing.T) {
	t.Parallel()
	c, err := New(Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.Name() != "ercot.gis" {
		t.Errorf("Name = %q, want ercot.gis", c.Name())
	}
	seeds := c.Seeds()
	if len(seeds) != 1 {
		t.Fatalf("Seeds returned %d jobs, want 1", len(seeds))
	}
	if seeds[0].Kind != core.KindDiscover {
		t.Errorf("seed kind = %q, want discover", seeds[0].Kind)
	}
	if seeds[0].ID == "" {
		t.Error("seed job has no deterministic ID")
	}
	// Determinism: two calls must produce the same ID.
	if again := c.Seeds(); again[0].ID != seeds[0].ID {
		t.Error("Seeds is not deterministic")
	}
}

func TestCrawler_UnknownJobKind(t *testing.T) {
	t.Parallel()
	c, _ := New(Config{})
	deps, _ := testDeps(t, nil)
	_, err := c.Handle(context.Background(), core.Job{Kind: "nonsense"}, deps)
	if !errors.Is(err, ErrUnknownJobKind) {
		t.Errorf("err = %v, want ErrUnknownJobKind", err)
	}
}

func TestCrawler_UnknownParseMode(t *testing.T) {
	t.Parallel()
	c, _ := New(Config{})
	deps, _ := testDeps(t, nil)
	_, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindParse,
		Params: map[string]string{ParamMode: "sideways"},
	}, deps)
	if err == nil || !strings.Contains(err.Error(), "sideways") {
		t.Errorf("err = %v, want an error naming the bad mode", err)
	}
}

// discoverServer serves the archive listing fixture and the workbook fixtures.
func discoverServer(t *testing.T) http.Handler {
	t.Helper()
	listing := readFixture(t, fixtureDocList)
	jun := readFixture(t, fixtureJun2026)
	jul := readFixture(t, fixtureJul2026)
	return robotsAllowAll(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "IceDocListJsonWS"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(listing)
		case strings.Contains(r.URL.Path, "mirDownload"):
			id := r.URL.Query().Get("doclookupId")
			w.Header().Set("Content-Type", "application/octet-stream")
			if id == "1245185620" { // GIS_Report_Jun2026
				_, _ = w.Write(jun)
				return
			}
			_, _ = w.Write(jul)
		default:
			http.NotFound(w, r)
		}
	})
}

func TestDiscover_EmitsOneFetchJobPerEdition(t *testing.T) {
	t.Parallel()
	deps, srv := testDeps(t, discoverServer(t))
	c, err := New(Config{
		Mode:                  IngestNetwork,
		AllowRobotsDisallowed: true,
		ListURL:               srv.URL + "/misapp/servlets/IceDocListJsonWS?reportTypeId=15933",
		DownloadBase:          srv.URL + "/misdownload/servlets/mirDownload?mimic_duns=000000000&doclookupId=",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	res, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(res.NextJobs) == 0 {
		t.Fatal("discover emitted no jobs")
	}

	// One job per distinct period after corrections are collapsed.
	periods := map[string]int{}
	for _, j := range res.NextJobs {
		if j.Kind != core.KindFetch {
			t.Errorf("job kind = %q, want fetch", j.Kind)
		}
		if j.Source != Source {
			t.Errorf("job source = %q, want %q", j.Source, Source)
		}
		if j.ID == "" {
			t.Error("job has no deterministic ID")
		}
		periods[j.Params[ParamPeriod]]++
	}
	for p, n := range periods {
		if n != 1 {
			t.Errorf("period %s got %d fetch jobs, want 1", p, n)
		}
	}
	// The fixture holds 14 archive entries: 12 GIS editions across 11 distinct
	// periods (July 2020 appears twice, as CORRECTION and CORRECTION2), plus 2
	// co-located battery reports that must be filtered out entirely.
	if len(res.NextJobs) != 11 {
		t.Errorf("emitted %d fetch jobs, want 11 (one per distinct GIS period)", len(res.NextJobs))
	}
}

// TestDiscover_IsIdempotent asserts a repeated discovery produces identical job
// IDs, so re-enqueueing the same work is detectable.
func TestDiscover_IsIdempotent(t *testing.T) {
	t.Parallel()
	deps, srv := testDeps(t, discoverServer(t))
	c, _ := New(Config{
		Mode:                  IngestNetwork,
		AllowRobotsDisallowed: true,
		ListURL:               srv.URL + "/misapp/servlets/IceDocListJsonWS",
		DownloadBase:          srv.URL + "/misdownload/servlets/mirDownload?doclookupId=",
	})
	first, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	second, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("discover again: %v", err)
	}
	if len(first.NextJobs) != len(second.NextJobs) {
		t.Fatalf("job counts differ: %d then %d", len(first.NextJobs), len(second.NextJobs))
	}
	for i := range first.NextJobs {
		if first.NextJobs[i].ID != second.NextJobs[i].ID {
			t.Errorf("job %d ID changed between runs: %s vs %s", i, first.NextJobs[i].ID, second.NextJobs[i].ID)
		}
	}
}

// TestDiscover_LimitKeepsNewest asserts a truncated crawl holds current data
// rather than the oldest history.
func TestDiscover_LimitKeepsNewest(t *testing.T) {
	t.Parallel()
	deps, srv := testDeps(t, discoverServer(t))
	c, _ := New(Config{
		Mode:                  IngestNetwork,
		AllowRobotsDisallowed: true,
		MaxEditions:           3,
		ListURL:               srv.URL + "/misapp/servlets/IceDocListJsonWS",
		DownloadBase:          srv.URL + "/misdownload/servlets/mirDownload?doclookupId=",
	})
	res, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(res.NextJobs) != 3 {
		t.Fatalf("got %d jobs, want 3", len(res.NextJobs))
	}
	var periods []string
	for _, j := range res.NextJobs {
		periods = append(periods, j.Params[ParamPeriod])
	}
	// The newest three GIS periods in the fixture.
	want := map[string]bool{"2026-05": true, "2026-06": true, "2026-07": true}
	for _, p := range periods {
		if !want[p] {
			t.Errorf("period %s is not among the newest three (%v)", p, periods)
		}
	}
}

// TestNetworkIngest_RefusedWithoutExplicitOptIn is the compliance test for this
// source's headline finding: ERCOT's robots.txt disallows /misapp and
// /misdownload for every user agent, and those are its only two endpoints.
//
// The refusal happens BEFORE any request goes out, so the disallowed path is
// never contacted — not even to be refused by the fetch layer.
func TestNetworkIngest_RefusedWithoutExplicitOptIn(t *testing.T) {
	t.Parallel()

	var hits int
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte("{}"))
	})
	deps, srv := testDeps(t, mux)

	// The crawler declares itself restricted, so a registry can exclude it from
	// default network runs.
	c, err := New(Config{ListURL: srv.URL + "/misapp/servlets/IceDocListJsonWS"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !c.RobotsRestricted() {
		t.Error("RobotsRestricted() = false; ERCOT disallows both of this source's endpoints")
	}

	// Asking for network ingest on a crawler without the override is refused.
	job := c.Seeds()[0]
	job.Params = map[string]string{ParamIngest: string(IngestNetwork)}
	_, err = c.Handle(context.Background(), job, deps)
	if err == nil {
		t.Fatal("network ingest succeeded without an explicit override")
	}
	if !errors.Is(err, ErrRobotsRestricted) {
		t.Errorf("err = %v, want ErrRobotsRestricted", err)
	}
	if hits != 0 {
		t.Errorf("%d requests were made to a disallowed host; the refusal must precede any request", hits)
	}
	// The error must tell an operator what the supported path is.
	for _, want := range []string{"drop", "robots.txt", "apiexplorer.ercot.com"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q: %v", want, err)
		}
	}

	// Configuring network mode without the override fails at construction, so
	// the mistake is caught at wiring time rather than on the first job.
	if _, err := New(Config{Mode: IngestNetwork}); !errors.Is(err, ErrRobotsRestricted) {
		t.Errorf("New(Mode: network) err = %v, want ErrRobotsRestricted", err)
	}
}

// TestDefaultModeIsDropIngest asserts the compliant path is the one you get
// without configuring anything.
func TestDefaultModeIsDropIngest(t *testing.T) {
	t.Parallel()
	c, err := New(Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got := c.ingestMode(core.Job{}); got != IngestDrop {
		t.Errorf("default ingest mode = %q, want %q", got, IngestDrop)
	}
	if c.dropDir() != DefaultDropDir {
		t.Errorf("default drop dir = %q, want %q", c.dropDir(), DefaultDropDir)
	}
}

// TestDiscoverDrop_IngestsRealWorkbooksFromADirectory exercises the whole
// default path: a directory of manually downloaded workbooks, through fetch and
// parse, to records.
func TestDiscoverDrop_IngestsRealWorkbooksFromADirectory(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	dropDir := t.TempDir()

	// Two consecutive real editions, named as a browser download leaves them.
	writeDrop(t, dropDir, "RPT.00015933.0000000000000000.20260701.151513000.GIS_Report_Jun2026.xlsx", fixtureJun2026)
	writeDrop(t, dropDir, "GIS_Report_July2026.xlsx", fixtureJul2026)
	// A file that is not a GIS edition must be ignored, not fail the run.
	writeDrop(t, dropDir, "Co-located_Battery_Identification_Report_June_2026.xlsx", fixtureJul2026)
	if err := os.WriteFile(filepath.Join(dropDir, "notes.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	c, err := New(Config{DropDir: dropDir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	res, err := c.Handle(ctx, c.Seeds()[0], deps)
	if err != nil {
		t.Fatalf("drop discover: %v", err)
	}
	if len(res.NextJobs) != 2 {
		t.Fatalf("got %d jobs, want 2 (the two GIS editions; the battery report and the text file are ignored)", len(res.NextJobs))
	}

	// Run the emitted fetch jobs: they read from disk, no HTTP client at all.
	var parseJobs []core.Job
	for _, j := range res.NextJobs {
		if j.Kind != core.KindFetch {
			t.Fatalf("job kind = %q, want fetch", j.Kind)
		}
		if j.Params[ParamDropPath] == "" {
			t.Error("a drop fetch job must name its file")
		}
		fres, err := c.Handle(ctx, j, deps)
		if err != nil {
			t.Fatalf("drop fetch: %v", err)
		}
		if len(fres.ArtifactKeys) != 1 {
			t.Fatalf("got %d artifact keys", len(fres.ArtifactKeys))
		}
		// Provenance is mandatory even for a manual capture.
		meta, err := deps.Store.Meta(ctx, fres.ArtifactKeys[0])
		if err != nil {
			t.Fatalf("meta: %v", err)
		}
		if meta[MetaIngestMode] != string(IngestDrop) {
			t.Errorf("ingest_mode = %q, want %q", meta[MetaIngestMode], IngestDrop)
		}
		if !strings.Contains(meta[MetaSourceURL], "ercot.com") {
			t.Errorf("source_url = %q, want the ERCOT product page", meta[MetaSourceURL])
		}
		if meta[MetaPeriod] == "" || meta[MetaContentSHA256] == "" {
			t.Error("period and content hash are mandatory")
		}
		parseJobs = append(parseJobs, fres.NextJobs...)
	}

	// The parse jobs produce records, and the newer one queues a diff.
	var sawDiff bool
	var totalRecords int
	for _, j := range parseJobs {
		pres, err := c.Handle(ctx, j, deps)
		if err != nil {
			t.Fatalf("drop parse: %v", err)
		}
		totalRecords += pres.RecordCount
		for _, n := range pres.NextJobs {
			if n.Params[ParamMode] == ModeDiff {
				sawDiff = true
				dres, err := c.Handle(ctx, n, deps)
				if err != nil {
					t.Fatalf("drop diff: %v", err)
				}
				if dres.RecordCount == 0 {
					t.Error("the diff between two real consecutive editions produced nothing")
				}
			}
		}
	}
	if totalRecords == 0 {
		t.Error("drop ingest produced no records")
	}
	if !sawDiff {
		t.Error("the newer edition should have queued a diff against its predecessor")
	}
}

func TestDiscoverDrop_MissingDirectoryIsALoudError(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	c, _ := New(Config{DropDir: filepath.Join(t.TempDir(), "absent")})
	_, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if err == nil {
		t.Fatal("a missing drop directory must be an error, not a silent no-op")
	}
	if !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("err = %v", err)
	}
}

func TestDiscoverDrop_EmptyDirectoryIsAnError(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	c, _ := New(Config{DropDir: t.TempDir()})
	_, err := c.Handle(context.Background(), c.Seeds()[0], deps)
	if !errors.Is(err, ErrNoEditions) {
		t.Errorf("err = %v, want ErrNoEditions — an empty drop directory must not look like success", err)
	}
}

// TestReadDropFile_RefusesPathsOutsideTheDropDirectory: the path arrives in a
// job parameter, which is attacker-influenced in the general case.
func TestReadDropFile_RefusesPathsOutsideTheDropDirectory(t *testing.T) {
	t.Parallel()
	dropDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.xlsx")
	if err := os.WriteFile(outside, []byte("PKsecret"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ := New(Config{DropDir: dropDir})

	for _, bad := range []string{
		outside,
		filepath.Join(dropDir, "..", "escape.xlsx"),
		filepath.Join(dropDir, "..", "..", "etc", "passwd"),
	} {
		if _, _, err := c.readDropFile(bad); err == nil {
			t.Errorf("readDropFile(%q) succeeded; it must refuse paths outside %q", bad, dropDir)
		}
	}

	// A symlink inside the drop directory pointing out of it is also refused.
	link := filepath.Join(dropDir, "link.xlsx")
	if err := os.Symlink(outside, link); err == nil {
		if _, _, err := c.readDropFile(link); err == nil {
			t.Error("a symlink escaping the drop directory must be refused")
		}
	}
}

// TestEditionFromFilename covers the naming conventions a manual download
// produces.
func TestEditionFromFilename(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		wantOK     bool
		wantPeriod Period
		wantPubDay string // "" = do not assert
	}{
		{
			name: "RPT.00015933.0000000000000000.20260803.153950829.GIS_Report_July2026.xlsx",
			// The ConstructedName carries the real publication timestamp.
			wantOK: true, wantPeriod: Period{2026, time.July}, wantPubDay: "2026-08-03",
		},
		{
			// A plain browser download: the period still resolves, and the
			// publish date falls back to the first of the following month —
			// deterministic, so a re-copied file cannot produce a second key.
			name: "GIS_Report_July2026.xlsx", wantOK: true,
			wantPeriod: Period{2026, time.July}, wantPubDay: "2026-08-01",
		},
		{name: "GIS_Report_December_2018.xlsx", wantOK: true, wantPeriod: Period{2018, time.December}},
		{name: "GIS_Report_July_2020_CORRECTION2.xlsx", wantOK: true, wantPeriod: Period{2020, time.July}},
		{name: "Co-located_Battery_Identification_Report_June_2026.xlsx", wantOK: false},
		{name: "notes.txt", wantOK: false},
		{name: "GIS_Report_July2026.csv", wantOK: false},
		{name: "random.xlsx", wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := EditionFromFilename(tc.name)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if got.Period != tc.wantPeriod {
				t.Errorf("period = %v, want %v", got.Period, tc.wantPeriod)
			}
			if got.ConstructedName != tc.name {
				t.Errorf("ConstructedName = %q, want the filename verbatim", got.ConstructedName)
			}
			if got.PublishDate.IsZero() {
				t.Error("an edition must never be undated")
			}
			if tc.wantPubDay != "" {
				if d := got.PublishDate.Format("2006-01-02"); d != tc.wantPubDay {
					t.Errorf("publish day = %s, want %s", d, tc.wantPubDay)
				}
			}
		})
	}
}

// TestEditionFromFilename_IsDeterministic is the idempotency guarantee: the
// object key embeds the publish date, so deriving it from anything mutable —
// notably the file's modification time — would ingest a re-copied file twice.
func TestEditionFromFilename_IsDeterministic(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"GIS_Report_July2026.xlsx",
		"RPT.00015933.0000000000000000.20260803.153950829.GIS_Report_July2026.xlsx",
	} {
		first, ok := EditionFromFilename(name)
		if !ok {
			t.Fatalf("%s should parse", name)
		}
		if first.PublishDate.IsZero() {
			t.Fatalf("%s: an edition must never be undated", name)
		}
		for i := 0; i < 5; i++ {
			again, _ := EditionFromFilename(name)
			if !again.PublishDate.Equal(first.PublishDate) {
				t.Fatalf("%s: publish date is not stable (%v vs %v)", name, again.PublishDate, first.PublishDate)
			}
			if ArtifactKey(again, contentSum([]byte("x"))) != ArtifactKey(first, contentSum([]byte("x"))) {
				t.Fatalf("%s: object key is not stable", name)
			}
		}
	}
}

func writeDrop(t *testing.T, dir, name, fixture string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), readFixture(t, fixture), 0o600); err != nil {
		t.Fatalf("write drop file: %v", err)
	}
}

func TestFetch_StoresBytesVerbatimWithProvenance(t *testing.T) {
	t.Parallel()
	deps, srv := testDeps(t, discoverServer(t))
	c, _ := New(Config{
		Mode:                  IngestNetwork,
		AllowRobotsDisallowed: true,
		ListURL:               srv.URL + "/misapp/servlets/IceDocListJsonWS",
		DownloadBase:          srv.URL + "/misdownload/servlets/mirDownload?doclookupId=",
	})
	ctx := context.Background()

	e := edition(t, "1245185620", 2026, time.June, 1)
	job := fetchJob(e, false)
	res, err := c.Handle(ctx, job, deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(res.ArtifactKeys) != 1 {
		t.Fatalf("got %d artifact keys, want 1", len(res.ArtifactKeys))
	}
	key := res.ArtifactKeys[0]

	// The stored bytes must be byte-identical to what the server sent.
	want := readFixture(t, fixtureJun2026)
	rc, err := deps.Store.Get(ctx, key)
	if err != nil {
		t.Fatalf("get artifact: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got := make([]byte, len(want)+1)
	n, _ := readFull(rc, got)
	if n != len(want) || string(got[:n]) != string(want) {
		t.Errorf("stored %d bytes, want the %d source bytes verbatim", n, len(want))
	}

	// Provenance metadata is mandatory: a record that cannot name its source
	// URL and fetch time is not shippable.
	meta, err := deps.Store.Meta(ctx, key)
	if err != nil {
		t.Fatalf("meta: %v", err)
	}
	for _, k := range []string{MetaSourceURL, MetaFetchedAt, MetaDocID, MetaPublishDate, MetaPeriod, MetaContentSHA256} {
		if meta[k] == "" {
			t.Errorf("metadata %q is empty", k)
		}
	}
	if meta[MetaPeriod] != "2026-06" {
		t.Errorf("period metadata = %q, want 2026-06", meta[MetaPeriod])
	}
	if !strings.Contains(meta[MetaSourceURL], "1245185620") {
		t.Errorf("source URL should name the document: %q", meta[MetaSourceURL])
	}

	// The follow-on parse job must be emitted.
	if len(res.NextJobs) != 1 || res.NextJobs[0].Kind != core.KindParse {
		t.Fatalf("expected one parse job, got %+v", res.NextJobs)
	}
	if res.NextJobs[0].Params[ParamArtifactKey] != key {
		t.Error("the parse job does not reference the stored artifact")
	}

	// A second fetch must be a no-op, not a re-download.
	res2, err := c.Handle(ctx, job, deps)
	if err != nil {
		t.Fatalf("second fetch: %v", err)
	}
	if !res2.NotModified {
		t.Error("re-fetching an already-stored artifact should report NotModified")
	}
	if res2.ArtifactKeys[0] != key {
		t.Errorf("second fetch resolved a different key: %q vs %q", res2.ArtifactKeys[0], key)
	}
}

// TestFetch_RejectsNonXLSXBody: ERCOT serves HTML error pages with a 200. A
// stored non-artifact looks exactly like a successful capture.
func TestFetch_RejectsNonXLSXBody(t *testing.T) {
	t.Parallel()
	deps, srv := testDeps(t, robotsAllowAll(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html><body>Service temporarily unavailable</body></html>"))
	}))
	c, _ := New(Config{Mode: IngestNetwork, AllowRobotsDisallowed: true, DownloadBase: srv.URL + "/misdownload?doclookupId="})
	e := edition(t, "999", 2026, time.June, 1)
	_, err := c.Handle(context.Background(), fetchJob(e, false), deps)
	if err == nil {
		t.Fatal("expected an error for an HTML body served as an xlsx")
	}
	if !strings.Contains(err.Error(), "not an xlsx") {
		t.Errorf("err = %v, want it to name the problem", err)
	}
	keys, _ := deps.Store.List(context.Background(), rawPrefix)
	if len(keys) != 0 {
		t.Errorf("a rejected body must not be stored, found %v", keys)
	}
}

func TestArtifactKey_LayoutMatchesArchitecture(t *testing.T) {
	t.Parallel()
	e := edition(t, "1258020955", 2026, time.August, 3)
	key := ArtifactKey(e, contentSum([]byte("x")))
	if !strings.HasPrefix(key, "raw/ercot/gis/2026/08/03/") {
		t.Errorf("key = %q, want the raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/ layout", key)
	}
	if !strings.HasSuffix(key, ".xlsx") {
		t.Errorf("key = %q, want the ConstructedName preserved", key)
	}
	// Round-trips through the key parser used for predecessor discovery.
	ref, ok := parseArtifactKey(key)
	if !ok {
		t.Fatalf("parseArtifactKey(%q) failed", key)
	}
	if ref.Period != (Period{2026, time.August}) {
		t.Errorf("recovered period %v, want 2026-08", ref.Period)
	}
}

func TestParseArtifactKey_RejectsForeignKeys(t *testing.T) {
	t.Parallel()
	for _, k := range []string{
		"", "raw/other/gis/2026/08/03/abc-x.xlsx",
		"raw/ercot/gis/2026/08/03/short-x.xlsx",
		"raw/ercot/gis/notadate/x/y/abcdef012345-GIS_Report_July2026.xlsx",
		"raw/ercot/gis/2026/08/03/abcdef012345-Co-located_Battery_Identification_Report_June_2026.xlsx",
	} {
		if _, ok := parseArtifactKey(k); ok {
			t.Errorf("parseArtifactKey(%q) accepted a key it should reject", k)
		}
	}
}

func readFull(r interface{ Read([]byte) (int, error) }, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := r.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, nil
		}
	}
	return total, nil
}
