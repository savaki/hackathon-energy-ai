package tceq_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/tceq"
)

// parseNSRFixture runs the parser over a fixture and returns the emitted
// applications in emission order.
func parseNSRFixture(t *testing.T, name string, log core.Logger) ([]tceq.NSRApplication, core.Result, *memStore) {
	t.Helper()
	store := newMemStore()
	res, err := tceq.ParseNSR(context.Background(), readFixture(t, name), tceq.NSRParseOptions{
		Store:       store,
		Log:         log,
		SourceURL:   "https://www2.tceq.texas.gov/airperm/index.cfm",
		ArtifactKey: "raw/tceq/nsr_application/2026/08/06/abc123def456-nsr.txt",
		FetchedAt:   testTime,
		UnitID:      tceq.UnitElectricGenerating,
	})
	if err != nil {
		t.Fatalf("ParseNSR: %v", err)
	}
	var apps []tceq.NSRApplication
	for _, env := range store.recordsUnder(t, "records/tceq/nsr_application/") {
		var a tceq.NSRApplication
		remarshal(t, env.Payload, &a)
		apps = append(apps, a)
	}
	return apps, res, store
}

func TestParseNSR_pipeDelimitedPaddedFieldsAreTrimmed(t *testing.T) {
	t.Parallel()
	apps, _, _ := parseNSRFixture(t, "nsr_unit8340.txt", nil)
	if len(apps) < 5 {
		t.Fatalf("parsed %d rows, want at least 5", len(apps))
	}
	a := apps[0]
	tests := []struct {
		field string
		got   string
		want  string
	}{
		{"ProgramArea", a.ProgramArea, "NSR"},
		{"PermitNumber", a.PermitNumber, "182467"},
		{"PermitType", a.PermitType, "STDPMT"},
		{"CustomerName", a.CustomerName, "VOLTAGRID LLC"},
		{"CNNumber", a.CNNumber, "CN606141234"},
		{"ProjectName", a.ProjectName, "ABI-1 EGU"},
		{"RegulatedEntity", a.RegulatedEntity, "RN112247101"},
		{"CountyName", a.CountyName, "DENTON"},
		{"Rules", a.Rules, "106.512"},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s = %q, want %q (padding must be stripped)", tt.field, tt.got, tt.want)
		}
		if tt.got != strings.TrimSpace(tt.got) {
			t.Errorf("%s = %q retains padding", tt.field, tt.got)
		}
	}
}

func TestParseNSR_interiorSpacesArePreserved(t *testing.T) {
	t.Parallel()
	apps, _, _ := parseNSRFixture(t, "nsr_unit8340.txt", nil)
	// Trimming padding must not collapse a legitimate multi-word value.
	var found bool
	for _, a := range apps {
		if a.RegionName == "REGION 04 - DFW METROPLEX" {
			found = true
		}
	}
	if !found {
		t.Error("no row carries the multi-word region name intact")
	}
}

func TestParseNSR_nullDateSentinelBecomesZeroTime(t *testing.T) {
	t.Parallel()
	apps, _, _ := parseNSRFixture(t, "nsr_unit8340.txt", nil)
	a := apps[0]
	if a.ReceivedDate.IsZero() {
		t.Error("ReceivedDate is zero; the fixture has a real 12/12/2025")
	}
	if got, want := a.ReceivedDate.Format("2006-01-02"), "2025-12-12"; got != want {
		t.Errorf("ReceivedDate = %s, want %s", got, want)
	}
	// "1-1-1900" is TCEQ's null placeholder. It must land as the zero time, not
	// as a real-looking 1900 date that a downstream sort would put first.
	if !a.CompleteDate.IsZero() {
		t.Errorf("CompleteDate = %v, want zero time for the 1-1-1900 sentinel", a.CompleteDate)
	}
	if !a.RenewalDate.IsZero() {
		t.Errorf("RenewalDate = %v, want zero time for the 1-1-1900 sentinel", a.RenewalDate)
	}
	if a.CompleteDate.Year() == 1900 {
		t.Error("CompleteDate is a literal 1900 date; test IsZero, never Year()==1900")
	}
}

func TestParseNSR_realDatesAreParsed(t *testing.T) {
	t.Parallel()
	apps, _, _ := parseNSRFixture(t, "nsr_unit8340.txt", nil)
	var completed *tceq.NSRApplication
	for i := range apps {
		if apps[i].PermitNumber == "166920" {
			completed = &apps[i]
		}
	}
	if completed == nil {
		t.Fatal("fixture row 166920 not parsed")
	}
	if got, want := completed.CompleteDate.Format("2006-01-02"), "2026-04-02"; got != want {
		t.Errorf("CompleteDate = %s, want %s", got, want)
	}
}

func TestExtractRN_prefersRegulatedEntityColumn(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		row  map[string]string
		want string
	}{
		{
			name: "RN in the Regulated Entity column",
			row:  map[string]string{"Regulated Entity": "RN112247101", "Project Name": "ABI-1 EGU"},
			want: "RN112247101",
		},
		{
			name: "padded RN is still found",
			row:  map[string]string{"Regulated Entity": "  RN112247101   "},
			want: "RN112247101",
		},
		{
			name: "lowercase RN is normalised",
			row:  map[string]string{"Regulated Entity": "rn112247101"},
			want: "RN112247101",
		},
		{
			name: "a facility NAME in Regulated Entity falls back to other columns",
			row:  map[string]string{"Regulated Entity": "AEP PIRKEY POWER PLANT", "Physical Location": "RN100214287 HWY 43"},
			want: "RN100214287",
		},
		{
			name: "a name with no RN anywhere returns empty, not an error",
			row:  map[string]string{"Regulated Entity": "AEP PIRKEY POWER PLANT", "Project Name": "PIRKEY"},
			want: "",
		},
		{
			name: "a CN number is not mistaken for an RN",
			row:  map[string]string{"Regulated Entity": "", "CN Number": "CN600123456"},
			want: "",
		},
		{
			name: "too few digits is not an RN",
			row:  map[string]string{"Regulated Entity": "RN12345"},
			want: "",
		},
		{
			name: "empty row",
			row:  map[string]string{},
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tceq.ExtractRN(tt.row); got != tt.want {
				t.Errorf("ExtractRN = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExtractRN_isDeterministicAcrossMapIterationOrder(t *testing.T) {
	t.Parallel()
	// Two RNs in non-preferred columns: the result must not depend on Go's
	// randomised map iteration, or the join key would flap between runs.
	row := map[string]string{
		"Regulated Entity":  "SOME PLANT NAME",
		"Physical Location": "RN100000001 MAIN ST",
		"Project Name":      "RN100000002 PROJECT",
	}
	first := tceq.ExtractRN(row)
	for range 50 {
		if got := tceq.ExtractRN(row); got != first {
			t.Fatalf("ExtractRN is unstable: got %q then %q", first, got)
		}
	}
}

func TestParseNSR_rowWithNameInsteadOfRN(t *testing.T) {
	t.Parallel()
	apps, res, _ := parseNSRFixture(t, "nsr_unit8340.txt", nil)
	var pirkey *tceq.NSRApplication
	for i := range apps {
		if apps[i].PermitNumber == "173044" {
			pirkey = &apps[i]
		}
	}
	if pirkey == nil {
		t.Fatal("fixture row 173044 not parsed")
	}
	if pirkey.RegulatedEntity != "AEP PIRKEY POWER PLANT" {
		t.Errorf("RegulatedEntity = %q, want the facility name", pirkey.RegulatedEntity)
	}
	if pirkey.RN != "" {
		t.Errorf("RN = %q, want empty: this row carries a name, not an RN", pirkey.RN)
	}
	if !strings.Contains(res.Notes, "with an RN") {
		t.Errorf("Notes does not report RN coverage: %q", res.Notes)
	}
}

func TestParseNSR_commaInsideFieldIsNotADelimiter(t *testing.T) {
	t.Parallel()
	apps, _, _ := parseNSRFixture(t, "nsr_unit8340.txt", nil)
	var found bool
	for _, a := range apps {
		if a.CustomerName == "BRAZOS ELECTRIC POWER COOPERATIVE, INC." {
			found = true
			if a.CountyName != "COOKE" {
				t.Errorf("CountyName = %q, want COOKE — a comma shifted the columns", a.CountyName)
			}
		}
	}
	if !found {
		t.Error("the comma-bearing customer name was not parsed intact")
	}
}

func TestParseNSR_raggedRowIsWarnedNotDropped(t *testing.T) {
	t.Parallel()
	log := &capturingLogger{}
	apps, res, _ := parseNSRFixture(t, "nsr_unit8340.txt", log)

	// The fixture's last row is truncated to six fields.
	var truncated *tceq.NSRApplication
	for i := range apps {
		if apps[i].PermitNumber == "999999" {
			truncated = &apps[i]
		}
	}
	if truncated == nil {
		t.Fatal("the ragged row was dropped; a truncated export must still yield its known fields")
	}
	if truncated.CustomerName != "TRUNCATED CO" {
		t.Errorf("CustomerName = %q, want the value the row did carry", truncated.CustomerName)
	}
	if truncated.CountyName != "" {
		t.Errorf("CountyName = %q, want empty for a field the row never had", truncated.CountyName)
	}
	if !strings.Contains(res.Notes, "malformed") {
		t.Errorf("Notes does not report the malformed row: %q", res.Notes)
	}
	if !log.contains("malformed row") {
		t.Error("no warning was logged for the ragged row")
	}
}

func TestParseNSR_schemaDriftOnMissingColumn(t *testing.T) {
	t.Parallel()
	// Rename one column, as a publisher eventually will.
	body := bytes.Replace(readFixture(t, "nsr_unit8340.txt"),
		[]byte("TCEQ Received Date"), []byte("TCEQ Rcvd Date   "), 1)

	store := newMemStore()
	_, err := tceq.ParseNSR(context.Background(), body, tceq.NSRParseOptions{
		Store:     store,
		SourceURL: "https://example.test/nsr",
		FetchedAt: testTime,
	})
	if !errors.Is(err, tceq.ErrSchemaDrift) {
		t.Fatalf("err = %v, want ErrSchemaDrift", err)
	}
	var drift *tceq.SchemaDriftError
	if !errors.As(err, &drift) {
		t.Fatalf("err is not a *SchemaDriftError: %v", err)
	}
	if len(drift.Missing) != 1 || drift.Missing[0] != "TCEQ Received Date" {
		t.Errorf("Missing = %v, want [TCEQ Received Date]", drift.Missing)
	}
	if len(drift.Unexpected) == 0 {
		t.Error("Unexpected is empty; the renamed column should be listed to identify the rename")
	}
	// Critical: nothing was written. Emitting rows with a silently empty
	// received date is the failure this check exists to prevent.
	if keys, _ := store.List(context.Background(), "records/"); len(keys) != 0 {
		t.Errorf("wrote %d record batches despite drift; want none", len(keys))
	}
}

func TestParseNSR_allTwentyColumnsAreRequired(t *testing.T) {
	t.Parallel()
	if len(tceq.NSRColumns) != 20 {
		t.Fatalf("NSRColumns = %d, want the 20 documented columns", len(tceq.NSRColumns))
	}
	for _, col := range tceq.NSRColumns {
		t.Run(col, func(t *testing.T) {
			header := strings.Join(tceq.NSRColumns, "|")
			broken := strings.Replace(header, col, "Renamed "+col, 1)
			_, err := tceq.ParseNSR(context.Background(), []byte(broken+"\r\n"), tceq.NSRParseOptions{
				Store: newMemStore(), SourceURL: "https://example.test/nsr", FetchedAt: testTime,
			})
			if !errors.Is(err, tceq.ErrSchemaDrift) {
				t.Errorf("removing %q did not produce ErrSchemaDrift: %v", col, err)
			}
		})
	}
}

func TestParseNSR_emptyResultIsNotAnError(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	res, err := tceq.ParseNSR(context.Background(), readFixture(t, "nsr_empty.txt"), tceq.NSRParseOptions{
		Store: store, SourceURL: "https://example.test/nsr", FetchedAt: testTime,
	})
	if err != nil {
		t.Fatalf("ParseNSR: %v", err)
	}
	if res.RecordCount != 0 {
		t.Errorf("RecordCount = %d, want 0", res.RecordCount)
	}
}

func TestParseNSR_coldFusionErrorBodyIsRejected(t *testing.T) {
	t.Parallel()
	_, err := tceq.ParseNSR(context.Background(), readFixture(t, "nsr_cfsqltype_error.html"),
		tceq.NSRParseOptions{Store: newMemStore(), SourceURL: "https://example.test/nsr", FetchedAt: testTime})
	if !errors.Is(err, tceq.ErrColdFusion) {
		t.Errorf("err = %v, want ErrColdFusion — an error page must never parse as zero rows", err)
	}
}

func TestParseNSR_idempotentRecordIDs(t *testing.T) {
	t.Parallel()
	first, _, _ := parseNSRFixture(t, "nsr_unit8340.txt", nil)
	_ = first

	ids := func() []string {
		store := newMemStore()
		if _, err := tceq.ParseNSR(context.Background(), readFixture(t, "nsr_unit8340.txt"),
			tceq.NSRParseOptions{
				Store: store, SourceURL: "https://www2.tceq.texas.gov/airperm/index.cfm",
				ArtifactKey: "raw/tceq/nsr_application/2026/08/06/abc-nsr.txt",
				FetchedAt:   testTime, UnitID: "8340",
			}); err != nil {
			t.Fatalf("ParseNSR: %v", err)
		}
		var out []string
		for _, e := range store.recordsUnder(t, "records/tceq/nsr_application/") {
			out = append(out, e.RecordID)
		}
		return out
	}

	a, b := ids(), ids()
	if len(a) == 0 {
		t.Fatal("no records emitted")
	}
	if len(a) != len(b) {
		t.Fatalf("record counts differ across runs: %d vs %d", len(a), len(b))
	}
	seen := map[string]bool{}
	for i := range a {
		if a[i] != b[i] {
			t.Errorf("RecordID[%d] differs across runs: %s vs %s", i, a[i], b[i])
		}
		if seen[a[i]] {
			t.Errorf("duplicate RecordID %s — the natural key collides", a[i])
		}
		seen[a[i]] = true
	}
}

func TestParseNSR_threePermitRowsSharingAnRNGetDistinctRecordIDs(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	if _, err := tceq.ParseNSR(context.Background(), readFixture(t, "nsr_unit8340.txt"),
		tceq.NSRParseOptions{Store: store, SourceURL: "https://example.test/nsr", FetchedAt: testTime}); err != nil {
		t.Fatalf("ParseNSR: %v", err)
	}
	ids := map[string]string{}
	for _, e := range store.recordsUnder(t, "records/tceq/nsr_application/") {
		var a tceq.NSRApplication
		remarshal(t, e.Payload, &a)
		if a.RN != "RN112247101" {
			continue
		}
		if prev, ok := ids[e.RecordID]; ok {
			t.Errorf("permits %s and %s share RecordID %s", prev, a.PermitNumber, e.RecordID)
		}
		ids[e.RecordID] = a.PermitNumber
	}
	if len(ids) != 3 {
		t.Errorf("got %d distinct records for RN112247101, want 3 (registration, PSD, GHG PSD)", len(ids))
	}
}

func TestParseNSR_envelopeCarriesProvenance(t *testing.T) {
	t.Parallel()
	_, _, store := parseNSRFixture(t, "nsr_unit8340.txt", nil)
	envs := store.recordsUnder(t, "records/tceq/nsr_application/")
	if len(envs) == 0 {
		t.Fatal("no records")
	}
	e := envs[0]
	if e.Source != "tceq" || e.Dataset != "nsr_application" {
		t.Errorf("Source/Dataset = %s/%s", e.Source, e.Dataset)
	}
	if e.SourceURL == "" || e.FetchedAt.IsZero() || e.ContentHash == "" {
		t.Errorf("envelope is missing provenance: %+v", e)
	}
	if e.ArtifactKey == "" {
		t.Error("ArtifactKey is empty; a parser fix would not be replayable")
	}
	// ObservedAt must be the filing date, not the fetch time.
	if e.ObservedAt.Equal(e.FetchedAt) {
		t.Error("ObservedAt equals FetchedAt; it must be the TCEQ Received Date")
	}
	if !e.ObservedAt.Equal(time.Date(2025, 12, 12, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("ObservedAt = %v, want the 2025-12-12 received date", e.ObservedAt)
	}
}

func TestParseNSR_unitIDIsRecordedOnEveryRow(t *testing.T) {
	t.Parallel()
	apps, _, _ := parseNSRFixture(t, "nsr_unit8340.txt", nil)
	for _, a := range apps {
		if a.UnitID != tceq.UnitElectricGenerating {
			t.Errorf("permit %s: UnitID = %q, want 8340", a.PermitNumber, a.UnitID)
		}
	}
}

// TestParseNSR_twoUnitExportsInOnePartitionBothSurvive is the source-level
// regression test for the part-key collision on the NSR export.
//
// The NSR crawler fans out over unit IDs — electric generating, natural gas
// EGU, engines and turbines are three separate queries — and each unit's export
// is a separate artifact and so a separate parse job. They all write
// NSRDataset, and the partition is the artifact's fetch time, so a single run
// puts every unit's records in one dt= partition. A date-range backfill fans
// out the same way over windows. The batch writer's part counter is per-writer
// and starts at zero, so before ParseNSR passed a discriminator every unit
// wrote part-0000 and only the last one to finish survived.
//
// The assertion is on the object store, not on the returned Result: each parse
// reported its own RecordCount and returned no error, which is exactly why a
// run could lose two thirds of its rows and still look healthy.
func TestParseNSR_twoUnitExportsInOnePartitionBothSurvive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newMemStore()

	// Two units queried in one run: different artifacts, one fetch time, hence
	// one partition.
	exports := []struct{ artifactKey, unitID string }{
		{"raw/tceq/nsr_application/2026/08/06/aaa111-unit8340.txt", tceq.UnitElectricGenerating},
		{"raw/tceq/nsr_application/2026/08/06/bbb222-unit15627.txt", tceq.UnitNaturalGasEGU},
	}
	perExport := make([]int, len(exports))
	for i, e := range exports {
		res, err := tceq.ParseNSR(ctx, readFixture(t, "nsr_unit8340.txt"), tceq.NSRParseOptions{
			Store:       store,
			SourceURL:   "https://www2.tceq.texas.gov/airperm/index.cfm",
			ArtifactKey: e.artifactKey,
			FetchedAt:   testTime,
			UnitID:      e.unitID,
		})
		if err != nil {
			t.Fatalf("ParseNSR(unit %s): %v", e.unitID, err)
		}
		perExport[i] = res.RecordCount
		if perExport[i] == 0 {
			t.Fatalf("unit %s emitted no records; the fixture cannot prove anything", e.unitID)
		}
	}

	prefix := "records/tceq/" + tceq.NSRDataset + "/"
	keys, err := store.List(ctx, prefix)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(keys) != len(exports) {
		t.Fatalf("store holds %d objects (%v), want %d — one unit's export overwrote another",
			len(keys), keys, len(exports))
	}

	// Objects surviving is not enough: two colliding writers with different
	// part counts leave a partition that is a silent blend of two exports, so
	// the records themselves are counted.
	want := perExport[0] + perExport[1]
	if got := len(store.recordsUnder(t, prefix)); got != want {
		t.Errorf("%d records survived, want %d (%d from unit %s + %d from unit %s)",
			got, want, perExport[0], exports[0].unitID, perExport[1], exports[1].unitID)
	}
}
