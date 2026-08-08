package ercot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

func TestEdition_DownloadURLAndRevision(t *testing.T) {
	t.Parallel()
	e := Edition{DocID: "1258020955"}
	got := e.DownloadURL()
	if !strings.HasPrefix(got, "https://www.ercot.com/misdownload/servlets/mirDownload?") {
		t.Errorf("DownloadURL = %q", got)
	}
	if !strings.Contains(got, "mimic_duns=000000000") {
		t.Error("the servlet requires the anonymous mimic_duns parameter")
	}
	if !strings.HasSuffix(got, "doclookupId=1258020955") {
		t.Errorf("DownloadURL = %q, want the DocID appended", got)
	}
	// A DocID from a third-party response is escaped, not interpolated raw.
	hostile := Edition{DocID: "1&x=../../etc/passwd"}
	if strings.Contains(hostile.DownloadURL(), "../") {
		t.Errorf("DocID was not escaped: %q", hostile.DownloadURL())
	}

	if e.IsRevision() {
		t.Error("a plain edition is not a revision")
	}
	if !(Edition{Revision: "CORRECTION2"}).IsRevision() {
		t.Error("a corrected edition should report IsRevision")
	}
}

func TestChangeRecord_String(t *testing.T) {
	t.Parallel()
	got := ChangeRecord{
		INR: "27INR0145", Field: "projected_cod", Class: ClassCODSlip,
		OldValue: "2027-09-30", NewValue: "2029-04-30",
		FromPeriod: "2026-06", ToPeriod: "2026-07",
	}.String()
	for _, want := range []string{"27INR0145", "projected_cod", "cod_slip", "2027-09-30", "2026-07"} {
		if !strings.Contains(got, want) {
			t.Errorf("String() = %q, want it to contain %q", got, want)
		}
	}
}

// TestHandle_ToleratesNilLoggerAndClock: core.Deps fields are optional in
// practice, and a nil logger must not be a nil dereference deep in a parse
// loop.
func TestHandle_ToleratesNilLoggerAndClock(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	deps.Log = nil
	deps.Clock = nil

	e := edition(t, "1258020955", 2026, time.July, 3)
	key := putArtifact(t, deps, fixtureJul2026, e)

	c, _ := New(Config{DisableDiff: true})
	res, err := c.Handle(context.Background(), snapshotParseJob(e, key, true), deps)
	if err != nil {
		t.Fatalf("parse with nil Log and Clock: %v", err)
	}
	if res.RecordCount == 0 {
		t.Error("no records")
	}
}

func TestHandle_MissingStoreIsNamed(t *testing.T) {
	t.Parallel()
	c, _ := New(Config{})
	_, err := c.Handle(context.Background(), core.Job{Kind: core.KindParse}, core.Deps{})
	if err == nil || !strings.Contains(err.Error(), "Store") {
		t.Errorf("err = %v, want an error naming the missing dependency", err)
	}
}

func TestNew_RejectsImpossibleConfig(t *testing.T) {
	t.Parallel()
	if _, err := New(Config{MaxEditions: -1}); err == nil {
		t.Error("a negative MaxEditions should be rejected at construction")
	}
	if _, err := New(Config{Mode: "sideways"}); err == nil {
		t.Error("an unknown ingest mode should be rejected at construction")
	}
}

// TestArtifactFilename_SanitisesHostileNames: ConstructedName comes from a
// third-party response and becomes a filesystem path.
func TestArtifactFilename_SanitisesHostileNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"../../etc/passwd",
		"a/b/c.xlsx",
		"..",
		"",
		strings.Repeat("x", 500) + ".xlsx",
		"nul\x00byte.xlsx",
	} {
		got := artifactFilename(Edition{ConstructedName: name, Period: Period{2026, time.July}})
		if got == "" {
			t.Errorf("artifactFilename(%q) returned empty", name)
		}
		if strings.ContainsAny(got, "/\\\x00") || strings.Contains(got, "..") {
			t.Errorf("artifactFilename(%q) = %q, still unsafe", name, got)
		}
		if len(got) > 160 {
			t.Errorf("artifactFilename(%q) is %d chars, over the bound", name, len(got))
		}
	}
}

// TestJobID_IsOrderIndependentAndCollisionResistant.
func TestJobID(t *testing.T) {
	t.Parallel()
	a := jobID(Source, core.KindFetch, map[string]string{"x": "1", "y": "2"})
	b := jobID(Source, core.KindFetch, map[string]string{"y": "2", "x": "1"})
	if a != b {
		t.Error("job IDs must not depend on map iteration order")
	}
	// The unit separator stops ("ab","c") colliding with ("a","bc").
	c1 := jobID(Source, core.KindFetch, map[string]string{"k": "ab", "l": "c"})
	c2 := jobID(Source, core.KindFetch, map[string]string{"k": "a", "l": "bc"})
	if c1 == c2 {
		t.Error("parameter values must not be concatenable into a collision")
	}
	if jobID(Source, core.KindFetch, nil) == jobID(Source, core.KindParse, nil) {
		t.Error("the job kind must contribute to the ID")
	}
}
