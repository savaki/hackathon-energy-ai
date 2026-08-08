package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/ercot"
)

// ercotFixtures are the two adjacent real GIS editions committed under the
// ercot package's testdata, and the drop-directory filenames they are copied
// to. The names matter: ercot.EditionFromFilename derives the report month from
// the FriendlyName embedded in them, and derives the publish date
// deterministically rather than from the file's modification time.
var ercotFixtures = []struct{ fixture, dropName string }{
	{"gis_edition_2026_06.xlsx", "GIS_Report_Jun2026.xlsx"},
	{"gis_edition_2026_07.xlsx", "GIS_Report_July2026.xlsx"},
}

// ercotTestdata is where the fixtures live, relative to this package.
const ercotTestdata = "../../internal/sources/ercot/testdata"

// recordKeyRE is docs/ARCHITECTURE.md's record layout, asserted rather than
// assumed: `aws s3 sync` is the whole migration precisely because this layout
// is identical locally and in S3, so a drift here breaks the deploy story.
//
// The `{disc}-` group is records.BatchConfig.Discriminator, and it is
// mandatory here on purpose. It is what stops two parse jobs sharing a dt=
// partition from both writing part-0000 and silently overwriting one another,
// and every production writer in the tree now sets it. Making the group
// optional would let a source that forgot the field pass this check, which is
// the regression this assertion exists to catch.
var recordKeyRE = regexp.MustCompile(
	`^records/[a-z0-9_.]+/[a-z0-9_]+/dt=\d{4}-\d{2}-\d{2}/part-[0-9a-f]{12}-\d{4}\.jsonl\.gz$`)

// stageERCOTDrop copies the fixtures into a drop directory and returns it.
func stageERCOTDrop(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "drop", "ercot")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create drop dir: %v", err)
	}
	for _, f := range ercotFixtures {
		body, err := os.ReadFile(filepath.Join(ercotTestdata, f.fixture))
		if err != nil {
			t.Fatalf("read fixture %s: %v", f.fixture, err)
		}
		if err := os.WriteFile(filepath.Join(dir, f.dropName), body, 0o644); err != nil {
			t.Fatalf("stage %s: %v", f.dropName, err)
		}
	}
	return dir
}

// TestEndToEnd_ercotDropDirectory is the offline proof: seed, run, and records
// on disk under the documented key layout, including a real month-over-month
// diff between two editions. No network, no AWS, no fixtures beyond two
// workbooks a human could have downloaded in a browser.
func TestEndToEnd_ercotDropDirectory(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	globals := []string{
		"--data-dir=" + dataDir,
		"--queue-dir=" + filepath.Join(root, "var", "queue"),
		"--state-db=" + filepath.Join(root, "var", "state.db"),
		"--drop-dir=" + stageERCOTDrop(t),
		"--log-level=error",
	}
	cli := func(args ...string) (int, string, string) {
		return runCLI(t, nil, append(slices.Clone(globals), args...)...)
	}

	// --- seed -------------------------------------------------------------
	code, _, stderr := cli("seed", "--source="+ercot.Source)
	if code != exitOK {
		t.Fatalf("seed exit code = %d (stderr: %s)", code, stderr)
	}

	// --- run --------------------------------------------------------------
	code, stdout, stderr := cli("--json", "run", "--source="+ercot.Source, "--workers=2")
	if code != exitOK {
		t.Fatalf("run exit code = %d (stderr: %s)", code, stderr)
	}
	var run runReport
	if err := json.Unmarshal([]byte(stdout), &run); err != nil {
		t.Fatalf("run output is not valid JSON: %v\n%s", err, stdout)
	}
	if run.Failed != 0 {
		t.Fatalf("run reported %d failure(s): %+v", run.Failed, run.Failures)
	}
	// One discover, two fetches, two snapshot parses, one diff.
	if run.Dispatched != 6 {
		t.Errorf("dispatched = %d, want 6 (discover + 2 fetch + 2 parse + 1 diff)", run.Dispatched)
	}
	if run.Records == 0 {
		t.Fatal("the run emitted no records; an offline drop-directory crawl must produce data")
	}
	if run.Interrupted || run.LimitReached {
		t.Errorf("run = %+v, want a clean drain", run)
	}

	// --- records on disk --------------------------------------------------
	code, stdout, stderr = cli("--json", "ls", "--prefix=records/")
	if code != exitOK {
		t.Fatalf("ls exit code = %d (stderr: %s)", code, stderr)
	}
	var listing lsReport
	if err := json.Unmarshal([]byte(stdout), &listing); err != nil {
		t.Fatalf("ls output is not valid JSON: %v", err)
	}
	if len(listing.Keys) == 0 {
		t.Fatal("no record parts were written")
	}
	for _, k := range listing.Keys {
		if !recordKeyRE.MatchString(k) {
			t.Errorf("record key %q does not match the layout in docs/ARCHITECTURE.md "+
				"(records/{source}/{dataset}/dt=YYYY-MM-DD/part-{disc}-NNNN.jsonl.gz)", k)
		}
	}

	// The diff dataset is the differentiating output and the thing a
	// single-edition run cannot produce.
	var diffKey string
	for _, k := range listing.Keys {
		if strings.Contains(k, "/"+ercot.DatasetChange+"/") {
			diffKey = k
			break
		}
	}
	if diffKey == "" {
		t.Fatalf("no %s part was written; the two-edition diff did not run.\nKeys: %v",
			ercot.DatasetChange, listing.Keys)
	}

	// --- the diff's contents ---------------------------------------------
	code, stdout, stderr = cli("--json", "inspect", "--key="+diffKey, "--limit=1")
	if code != exitOK {
		t.Fatalf("inspect exit code = %d (stderr: %s)", code, stderr)
	}
	var obj inspectReport
	if err := json.Unmarshal([]byte(stdout), &obj); err != nil {
		t.Fatalf("inspect output is not valid JSON: %v", err)
	}
	if obj.RecordCount == 0 {
		t.Fatal("the diff part holds no change records; two different editions must differ")
	}
	if obj.Meta["from_period"] != "2026-06" || obj.Meta["period"] != "2026-07" {
		t.Errorf("diff metadata = %v, want a 2026-06 → 2026-07 comparison", obj.Meta)
	}
	if len(obj.Records) != 1 {
		t.Fatalf("inspect --limit=1 returned %d records", len(obj.Records))
	}

	var envelope struct {
		Source      string `json:"source"`
		Dataset     string `json:"dataset"`
		RecordID    string `json:"record_id"`
		SourceURL   string `json:"source_url"`
		ArtifactKey string `json:"artifact_key"`
		ContentHash string `json:"content_hash"`
	}
	if err := json.Unmarshal(obj.Records[0], &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	// Provenance is mandatory, not decorative: a record that cannot name the
	// artifact it came from is not shippable.
	for name, got := range map[string]string{
		"record_id": envelope.RecordID, "source_url": envelope.SourceURL,
		"artifact_key": envelope.ArtifactKey, "content_hash": envelope.ContentHash,
	} {
		if got == "" {
			t.Errorf("envelope.%s is empty; provenance fields are mandatory", name)
		}
	}
	if envelope.Source != ercot.EnvelopeSource || envelope.Dataset != ercot.DatasetChange {
		t.Errorf("envelope source/dataset = %q/%q, want %q/%q",
			envelope.Source, envelope.Dataset, ercot.EnvelopeSource, ercot.DatasetChange)
	}

	// --- raw bytes round-trip --------------------------------------------
	// `inspect --raw` streams the object verbatim, which is what makes a stored
	// artifact replayable outside this tool.
	code, stdout, stderr = cli("inspect", "--key="+diffKey, "--raw")
	if code != exitOK {
		t.Fatalf("inspect --raw exit code = %d (stderr: %s)", code, stderr)
	}
	if len(stdout) != obj.Bytes {
		t.Errorf("--raw wrote %d bytes, want the object's %d", len(stdout), obj.Bytes)
	}
	if !strings.HasPrefix(stdout, "\x1f\x8b") {
		t.Error("--raw output is not gzip; the bytes were transformed on the way out")
	}

	// --- stats agree with what is on disk ---------------------------------
	code, stdout, stderr = cli("--json", "stats")
	if code != exitOK {
		t.Fatalf("stats exit code = %d (stderr: %s)", code, stderr)
	}
	var stats statsReport
	if err := json.Unmarshal([]byte(stdout), &stats); err != nil {
		t.Fatalf("stats output is not valid JSON: %v", err)
	}
	if stats.Queue.Pending != 0 || stats.Queue.Leased != 0 || stats.Queue.Dead != 0 {
		t.Errorf("queue after a clean drain = %+v, want empty with no dead letters", stats.Queue)
	}
	if stats.Artifacts != 2 {
		t.Errorf("artifacts = %d, want the 2 captured editions", stats.Artifacts)
	}
	if got := stats.RecordsBySource[ercot.EnvelopeSource]; got != run.Records {
		t.Errorf("stats counted %d records for %s, but the run emitted %d",
			got, ercot.EnvelopeSource, run.Records)
	}

	// --- re-running is idempotent ----------------------------------------
	code, _, stderr = cli("seed", "--source="+ercot.Source)
	if code != exitOK {
		t.Fatalf("second seed exit code = %d (stderr: %s)", code, stderr)
	}
	code, stdout, stderr = cli("--json", "run", "--source="+ercot.Source, "--workers=2")
	if code != exitOK {
		t.Fatalf("second run exit code = %d (stderr: %s)", code, stderr)
	}
	var second runReport
	if err := json.Unmarshal([]byte(stdout), &second); err != nil {
		t.Fatalf("second run output is not valid JSON: %v", err)
	}
	if second.Failed != 0 {
		t.Fatalf("second run reported %d failure(s): %+v", second.Failed, second.Failures)
	}

	code, stdout, stderr = cli("--json", "ls", "--prefix=records/")
	if code != exitOK {
		t.Fatalf("second ls exit code = %d (stderr: %s)", code, stderr)
	}
	var relisted lsReport
	if err := json.Unmarshal([]byte(stdout), &relisted); err != nil {
		t.Fatalf("second ls output is not valid JSON: %v", err)
	}
	if !slices.Equal(relisted.Keys, listing.Keys) {
		t.Errorf("a replay changed the key set.\nbefore: %v\nafter:  %v", listing.Keys, relisted.Keys)
	}
}

// A missing drop directory must fail loudly. Reporting "nothing to do" here
// would be indistinguishable from a month in which ERCOT published nothing,
// which is the exact ambiguity this pipeline refuses to ship.
func TestEndToEnd_missingDropDirectoryFailsLoudly(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	args := []string{
		"--data-dir=" + filepath.Join(root, "data"),
		"--queue-dir=" + filepath.Join(root, "var", "queue"),
		"--state-db=" + filepath.Join(root, "var", "state.db"),
		"--drop-dir=" + filepath.Join(root, "definitely", "absent"),
		"--log-level=error",
	}
	if code, _, stderr := runCLI(t, nil, append(slices.Clone(args), "seed", "--source="+ercot.Source)...); code != exitOK {
		t.Fatalf("seed exit code = %d (stderr: %s)", code, stderr)
	}

	code, stdout, stderr := runCLI(t, nil, append(slices.Clone(args), "run", "--source="+ercot.Source)...)
	if code == exitOK {
		t.Fatalf("run succeeded with no drop directory; it must fail loudly.\n%s", stdout)
	}
	combined := stdout + stderr
	if !strings.Contains(combined, "drop directory") {
		t.Errorf("the failure does not name the missing drop directory:\n%s", combined)
	}
}
