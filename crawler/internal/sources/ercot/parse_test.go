package ercot

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// parseFixture runs a snapshot parse over a fixture and returns the emitted
// envelopes grouped by dataset.
func parseFixture(t *testing.T, fixture string, e Edition, cfg Config) (core.Deps, core.Result, map[string][]core.Envelope) {
	t.Helper()
	deps, _ := testDeps(t, nil)
	key := putArtifact(t, deps, fixture, e)

	c, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	job := snapshotParseJob(e, key, cfg.DisableDiff)
	res, err := c.Handle(context.Background(), job, deps)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return deps, res, readAllRecords(t, deps, res.RecordKeys)
}

// readAllRecords decodes every emitted batch part, grouped by dataset.
func readAllRecords(t *testing.T, deps core.Deps, keys []string) map[string][]core.Envelope {
	t.Helper()
	out := map[string][]core.Envelope{}
	for _, k := range keys {
		rc, err := deps.Store.Get(context.Background(), k)
		if err != nil {
			t.Fatalf("get %s: %v", k, err)
		}
		body, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", k, err)
		}
		envs, err := records.ReadBatch(bytes.NewReader(body))
		if err != nil {
			t.Fatalf("decode %s: %v", k, err)
		}
		for _, e := range envs {
			out[e.Dataset] = append(out[e.Dataset], e)
		}
	}
	return out
}

// payloadInto re-decodes an envelope's payload into a typed value. The batch is
// JSON on disk, so the payload comes back as a map.
func payloadInto[T any](t *testing.T, env core.Envelope, dst *T) {
	t.Helper()
	b, err := records.CanonicalJSON(env.Payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
}

func TestParseSnapshot_ModernEditionEmitsEveryDataset(t *testing.T) {
	t.Parallel()
	e := edition(t, "1258020955", 2026, time.July, 3)
	_, res, byDataset := parseFixture(t, fixtureJul2026, e, Config{DisableDiff: true})

	if res.RecordCount == 0 {
		t.Fatal("no records emitted")
	}
	for _, ds := range []string{
		DatasetLargeGen, DatasetSmallGen, DatasetInactive,
		DatasetCancellation, DatasetCommissioning,
	} {
		if len(byDataset[ds]) == 0 {
			t.Errorf("dataset %s emitted no records", ds)
		}
	}

	// Provenance is mandatory on every record: a record that cannot name its
	// source URL and fetch time is not shippable.
	for ds, envs := range byDataset {
		for _, env := range envs {
			if env.Source != EnvelopeSource {
				t.Errorf("%s: Source = %q, want %q", ds, env.Source, EnvelopeSource)
			}
			if env.SourceURL == "" {
				t.Errorf("%s: record %s has no SourceURL", ds, env.RecordID)
			}
			if env.ArtifactKey == "" {
				t.Errorf("%s: record %s has no ArtifactKey", ds, env.RecordID)
			}
			if env.FetchedAt.IsZero() {
				t.Errorf("%s: record %s has no FetchedAt", ds, env.RecordID)
			}
			if env.ContentHash == "" {
				t.Errorf("%s: record %s has no ContentHash", ds, env.RecordID)
			}
		}
	}
}

// TestParseSnapshot_ObservedAtIsThePublishDateNotTheFetchTime is an explicit
// requirement: diffing and stage-change detection key off ObservedAt.
func TestParseSnapshot_ObservedAtIsThePublishDateNotTheFetchTime(t *testing.T) {
	t.Parallel()
	e := edition(t, "1258020955", 2026, time.July, 3)
	_, _, byDataset := parseFixture(t, fixtureJul2026, e, Config{DisableDiff: true})

	envs := byDataset[DatasetLargeGen]
	if len(envs) == 0 {
		t.Fatal("no large-gen records")
	}
	wantObserved := e.PublishDate.UTC()
	for _, env := range envs {
		if !env.ObservedAt.Equal(wantObserved) {
			t.Fatalf("ObservedAt = %v, want the edition's PublishDate %v", env.ObservedAt, wantObserved)
		}
		if env.ObservedAt.Equal(env.FetchedAt) {
			t.Fatal("ObservedAt must not be the fetch time")
		}
	}
}

// TestParseSnapshot_QuirksSurviveTheRealWorkbook walks the actual ERCOT bytes
// and asserts each documented quirk was handled.
func TestParseSnapshot_QuirksSurviveTheRealWorkbook(t *testing.T) {
	t.Parallel()
	e := edition(t, "1258020955", 2026, time.July, 3)
	_, _, byDataset := parseFixture(t, fixtureJul2026, e, Config{DisableDiff: true})

	projects := map[string]ProjectRecord{}
	for _, env := range byDataset[DatasetLargeGen] {
		var p ProjectRecord
		payloadInto(t, env, &p)
		projects[p.INR] = p
	}
	if len(projects) < 20 {
		t.Fatalf("only %d projects parsed from the fixture", len(projects))
	}

	t.Run("negative_capacity_is_kept", func(t *testing.T) {
		p, ok := projects["18INR0064"]
		if !ok {
			t.Skip("fixture row absent")
		}
		if p.CapacityMW != -7.2 {
			t.Errorf("18INR0064 CapacityMW = %v, want -7.2 (a repowering net change)", p.CapacityMW)
		}
		if !p.CapacityStated {
			t.Error("a negative capacity must still report CapacityStated")
		}
	})

	t.Run("zero_capacity_is_kept", func(t *testing.T) {
		// A stated zero must be distinguishable from a blank cell.
		p, ok := projects["26INR0118"]
		if !ok {
			t.Skip("fixture row absent")
		}
		if p.CapacityMW != 0 || !p.CapacityStated {
			t.Errorf("26INR0118 = (%v, stated=%v), want a stated zero", p.CapacityMW, p.CapacityStated)
		}
	})

	t.Run("all_three_permit_states_appear_on_named_rows", func(t *testing.T) {
		// Real rows from the July 2026 edition, one per state.
		want := map[string]PermitState{
			"29INR0068": PermitObtained,            // a dated air permit
			"18INR0064": PermitNotRequired,         // explicitly not required
			"24INR0372": PermitRequiredNotObtained, // blank: required, not yet obtained
		}
		for inr, state := range want {
			p, ok := projects[inr]
			if !ok {
				t.Errorf("fixture row %s missing", inr)
				continue
			}
			if p.Permits.Air.State != state {
				t.Errorf("%s air permit = %q, want %q", inr, p.Permits.Air.State, state)
			}
			if state == PermitObtained && p.Permits.Air.Date.IsZero() {
				t.Errorf("%s air permit is obtained but carries no date", inr)
			}
		}
	})

	t.Run("gas_prime_movers_classify_distinctly", func(t *testing.T) {
		want := map[string]GenerationClass{
			"29INR0068": ClassGasCombinedCycle, // GAS/CC
			"28INR0413": ClassGasEngine,        // GAS/IC
			"26INR0394": ClassBattery,          // OTH/BA
			"24INR0372": ClassSolar,            // SOL/PV
			"18INR0064": ClassWind,             // WIN/WT
		}
		for inr, class := range want {
			p, ok := projects[inr]
			if !ok {
				t.Errorf("fixture row %s missing", inr)
				continue
			}
			if p.Class != class {
				t.Errorf("%s (%s/%s) classified as %q, want %q", inr, p.Fuel, p.Technology, p.Class, class)
			}
		}
	})

	t.Run("fuel_OTH_technology_BA_is_a_battery", func(t *testing.T) {
		found := 0
		for _, p := range projects {
			if p.Fuel == "OTH" && p.Technology == "BA" {
				found++
				if p.Class != ClassBattery {
					t.Errorf("%s Fuel=OTH Technology=BA classified as %q, want battery", p.INR, p.Class)
				}
			}
		}
		if found == 0 {
			t.Error("fixture should contain OTH/BA battery rows")
		}
	})

	t.Run("permits_are_tri_state", func(t *testing.T) {
		var blank, notRequired, dated int
		for _, p := range projects {
			switch p.Permits.Air.State {
			case PermitRequiredNotObtained:
				blank++
			case PermitNotRequired:
				notRequired++
			case PermitObtained:
				dated++
			}
		}
		if blank == 0 || notRequired == 0 {
			t.Errorf("expected both blank and Not Required air permits, got blank=%d notRequired=%d dated=%d",
				blank, notRequired, dated)
		}
	})

	t.Run("no_date_is_ever_year_1900", func(t *testing.T) {
		for _, p := range projects {
			for name, d := range map[string]time.Time{
				"ProjectedCOD":      p.ProjectedCOD,
				"IASigned":          p.Milestones.IASigned,
				"ScreeningStarted":  p.Milestones.ScreeningStudyStarted,
				"ConstructionStart": p.Milestones.ConstructionStart,
				"PG691":             p.PlanningGuide.Section69Part1,
				"PGQSA":             p.PlanningGuide.QSASection59,
				"AirPermitDate":     p.Permits.Air.Date,
			} {
				if !d.IsZero() && d.Year() < 1990 {
					t.Errorf("%s %s = %v: the 1-1-1900 sentinel leaked through", p.INR, name, d)
				}
			}
		}
	})

	t.Run("poi_raw_is_always_retained", func(t *testing.T) {
		for _, p := range projects {
			if strings.TrimSpace(p.POI.Raw) == "" {
				t.Errorf("%s has an empty POI.Raw", p.INR)
			}
		}
	})

	t.Run("footnote_rows_are_not_records", func(t *testing.T) {
		for inr := range projects {
			if !IsINR(inr) {
				t.Errorf("a non-INR row became a record: %q", inr)
			}
		}
	})

	t.Run("stacked_header_columns_are_populated", func(t *testing.T) {
		// These columns have no text at all on the header row; their names
		// begin on row 32. Without stacked-header composition every one of them
		// would be empty on every record.
		var siteControl, finSec, pgAny, changeInd int
		for _, p := range projects {
			if !p.Milestones.SiteControlProofApproved.IsZero() {
				siteControl++
			}
			if p.FinancialSecurityAndNTP != "" {
				finSec++
			}
			if !p.PlanningGuide.Section69Part1.IsZero() || !p.PlanningGuide.QSASection59.IsZero() {
				pgAny++
			}
			if p.ChangeIndicators != "" {
				changeInd++
			}
		}
		if siteControl == 0 {
			t.Error("no site-control dates parsed: the stacked header column was lost")
		}
		if finSec == 0 {
			t.Error("no financial-security values parsed: the stacked header column was lost")
		}
		if pgAny == 0 {
			t.Error("no Planning Guide dates parsed: the stacked header columns were lost")
		}
		if changeInd == 0 {
			t.Error("no change indicators parsed: the stacked header column was lost")
		}
	})

	t.Run("project_splits_are_flagged_not_merged", func(t *testing.T) {
		var splits int
		for _, p := range projects {
			if p.SplitSuffix != "" {
				splits++
				if p.BaseINR == p.INR {
					t.Errorf("%s has a split suffix but BaseINR equals INR", p.INR)
				}
			}
		}
		if splits == 0 {
			t.Skip("fixture has no split projects")
		}
	})
}

// TestParseSnapshot_LegacyLayout asserts the pre-2019 workbook parses through
// the same code, and that its 1-1-1900 sentinels become zero times.
func TestParseSnapshot_LegacyLayout(t *testing.T) {
	t.Parallel()
	e := edition(t, "721696919", 2018, time.December, 29)
	_, res, byDataset := parseFixture(t, fixtureLegacy, e, Config{DisableDiff: true})

	if len(byDataset[DatasetLargeGen]) == 0 {
		t.Fatal("legacy Project Details sheet produced no records")
	}
	// The legacy workbook has no small-gen or inactive sheet; that must be a
	// skip, not a failure.
	if len(byDataset[DatasetSmallGen]) != 0 {
		t.Error("the 2018 layout has no small-gen sheet")
	}
	if res.RecordCount == 0 {
		t.Fatal("no records")
	}

	var sawLegacyLayout, sawPhase bool
	for _, env := range byDataset[DatasetLargeGen] {
		var p ProjectRecord
		payloadInto(t, env, &p)
		if p.Edition.Layout == LayoutLegacy {
			sawLegacyLayout = true
		}
		if p.StudyPhase != "" {
			sawPhase = true
		}
		// The legacy fixture carries real 1-1-1900 sentinels in IA Signed and
		// the Planning Guide columns.
		for name, d := range map[string]time.Time{
			"IASigned": p.Milestones.IASigned,
			"PG691":    p.PlanningGuide.Section69Part1,
			"PGQSA":    p.PlanningGuide.QSASection59,
		} {
			if !d.IsZero() && d.Year() < 1990 {
				t.Errorf("%s %s = %v: the 1-1-1900 sentinel leaked through", p.INR, name, d)
			}
		}
	}
	if !sawLegacyLayout {
		t.Error("records should be tagged with the legacy layout")
	}
	if !sawPhase {
		t.Error(`"GINR Study Phase" did not resolve through the "GIM Study Phase" alias`)
	}
}

// TestParseSnapshot_IsIdempotent is the explicit idempotency requirement:
// running the same parse job twice must produce identical RecordIDs and no
// duplicates.
func TestParseSnapshot_IsIdempotent(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	e := edition(t, "1258020955", 2026, time.July, 3)
	key := putArtifact(t, deps, fixtureJul2026, e)
	c, _ := New(Config{DisableDiff: true})
	job := snapshotParseJob(e, key, true)
	ctx := context.Background()

	first, err := c.Handle(ctx, job, deps)
	if err != nil {
		t.Fatalf("first parse: %v", err)
	}
	firstBytes := snapshotObjects(t, deps, first.RecordKeys)

	second, err := c.Handle(ctx, job, deps)
	if err != nil {
		t.Fatalf("second parse: %v", err)
	}
	secondBytes := snapshotObjects(t, deps, second.RecordKeys)

	if first.RecordCount != second.RecordCount {
		t.Errorf("record counts differ: %d then %d", first.RecordCount, second.RecordCount)
	}
	if len(first.RecordKeys) != len(second.RecordKeys) {
		t.Fatalf("part counts differ: %v vs %v", first.RecordKeys, second.RecordKeys)
	}
	for i := range first.RecordKeys {
		if first.RecordKeys[i] != second.RecordKeys[i] {
			t.Errorf("part key %d changed: %q -> %q", i, first.RecordKeys[i], second.RecordKeys[i])
		}
	}
	// Byte-identical output means a re-parse is a detectable no-op rather than
	// a duplicate write.
	for k, want := range firstBytes {
		got, ok := secondBytes[k]
		if !ok {
			t.Errorf("part %q vanished on the second run", k)
			continue
		}
		if !bytes.Equal(want, got) {
			t.Errorf("part %q is not byte-identical across runs", k)
		}
	}

	// And no RecordID may be emitted twice within a run.
	firstIDs := recordIDs(t, deps, first.RecordKeys)
	secondIDs := recordIDs(t, deps, second.RecordKeys)
	if len(firstIDs) != len(secondIDs) {
		t.Fatalf("distinct RecordID counts differ: %d vs %d", len(firstIDs), len(secondIDs))
	}
	for id, n := range firstIDs {
		if n != 1 {
			t.Errorf("RecordID %s emitted %d times in one run — duplicates", id, n)
		}
		if secondIDs[id] != n {
			t.Errorf("RecordID %s appeared %d times then %d times", id, n, secondIDs[id])
		}
	}
}

func snapshotObjects(t *testing.T, deps core.Deps, keys []string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, k := range keys {
		rc, err := deps.Store.Get(context.Background(), k)
		if err != nil {
			t.Fatalf("get %s: %v", k, err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", k, err)
		}
		out[k] = b
	}
	return out
}

func recordIDs(t *testing.T, deps core.Deps, keys []string) map[string]int {
	t.Helper()
	ids := map[string]int{}
	for _, envs := range readAllRecords(t, deps, keys) {
		for _, e := range envs {
			ids[e.RecordID]++
		}
	}
	return ids
}

// TestRecordIDIncludesThePeriod asserts the natural key includes the edition
// month, so the same project in two editions is two records rather than one
// silently overwriting the other.
func TestRecordIDIncludesThePeriod(t *testing.T) {
	t.Parallel()
	junID := records.RecordID(EnvelopeSource, DatasetLargeGen, "16INR0049", "2026-06")
	julID := records.RecordID(EnvelopeSource, DatasetLargeGen, "16INR0049", "2026-07")
	if junID == julID {
		t.Error("the same project in two editions must not collapse to one RecordID")
	}
	if again := records.RecordID(EnvelopeSource, DatasetLargeGen, "16INR0049", "2026-06"); again != junID {
		t.Error("RecordID is not deterministic")
	}
}

func TestParseSnapshot_KeyLayout(t *testing.T) {
	t.Parallel()
	e := edition(t, "1258020955", 2026, time.July, 3)
	_, res, _ := parseFixture(t, fixtureJul2026, e, Config{DisableDiff: true})
	if len(res.RecordKeys) == 0 {
		t.Fatal("no record parts written")
	}
	for _, k := range res.RecordKeys {
		if !strings.HasPrefix(k, "records/ercot/gis_") {
			t.Errorf("key %q does not follow records/{source}/{dataset}/", k)
		}
		// Partitioned on the edition's publish date, not the fetch time, so a
		// replay lands in the same partition.
		if !strings.Contains(k, "dt=2026-07-03") {
			t.Errorf("key %q should be partitioned on the edition's publish date", k)
		}
		if !strings.HasSuffix(k, ".jsonl.gz") {
			t.Errorf("key %q should be gzipped JSONL", k)
		}
	}
}

// TestParseSnapshot_EmitsExactlyOneDiffJobForTheNewAdjacentPair.
func TestParseSnapshot_EmitsExactlyOneDiffJobForTheNewAdjacentPair(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	jun := edition(t, "1245185620", 2026, time.June, 1)
	jul := edition(t, "1258020955", 2026, time.July, 3)
	junKey := putArtifact(t, deps, fixtureJun2026, jun)
	julKey := putArtifact(t, deps, fixtureJul2026, jul)

	c, _ := New(Config{})
	ctx := context.Background()

	// The oldest stored edition has no predecessor, which is normal and must
	// not fail the parse.
	res, err := c.Handle(ctx, snapshotParseJob(jun, junKey, false), deps)
	if err != nil {
		t.Fatalf("parse June: %v", err)
	}
	for _, j := range res.NextJobs {
		if j.Params[ParamMode] == ModeDiff {
			t.Error("the oldest edition should not emit a diff job")
		}
	}

	// The newer edition diffs against exactly one predecessor.
	res, err = c.Handle(ctx, snapshotParseJob(jul, julKey, false), deps)
	if err != nil {
		t.Fatalf("parse July: %v", err)
	}
	var diffs []core.Job
	for _, j := range res.NextJobs {
		if j.Params[ParamMode] == ModeDiff {
			diffs = append(diffs, j)
		}
	}
	if len(diffs) != 1 {
		t.Fatalf("got %d diff jobs, want exactly 1 (only the new adjacent pair)", len(diffs))
	}
	if diffs[0].Params[ParamFromKey] != junKey {
		t.Errorf("from_key = %q, want the June artifact %q", diffs[0].Params[ParamFromKey], junKey)
	}
	if diffs[0].Params[ParamToKey] != julKey {
		t.Errorf("to_key = %q, want the July artifact %q", diffs[0].Params[ParamToKey], julKey)
	}
	if diffs[0].Params[ParamFromPeriod] != "2026-06" || diffs[0].Params[ParamToPeriod] != "2026-07" {
		t.Errorf("periods = %q -> %q, want 2026-06 -> 2026-07",
			diffs[0].Params[ParamFromPeriod], diffs[0].Params[ParamToPeriod])
	}
}

func TestParseSnapshot_MissingArtifactIsAClearError(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	c, _ := New(Config{})
	_, err := c.Handle(context.Background(), core.Job{
		Kind: core.KindParse,
		Params: map[string]string{
			ParamArtifactKey: "raw/ercot/gis/2026/07/03/abcdef012345-nope.xlsx",
			ParamPeriod:      "2026-07",
			ParamPublishDate: "2026-07-03T15:39:49-05:00",
		},
	}, deps)
	if err == nil {
		t.Fatal("expected an error for a missing artifact")
	}
	if !strings.Contains(err.Error(), "read artifact") {
		t.Errorf("err = %v, want it to name the operation", err)
	}
}

func TestParseSnapshot_RequiresArtifactKey(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	c, _ := New(Config{})
	_, err := c.Handle(context.Background(), core.Job{Kind: core.KindParse}, deps)
	if err == nil || !strings.Contains(err.Error(), ParamArtifactKey) {
		t.Errorf("err = %v, want an error naming the missing param", err)
	}
}

// TestRecordPartsAreGzip guards the assumption that record parts really are
// gzip: an uncompressed object under a .jsonl.gz key breaks every reader.
func TestRecordPartsAreGzip(t *testing.T) {
	t.Parallel()
	e := edition(t, "1258020955", 2026, time.July, 3)
	deps, res, _ := parseFixture(t, fixtureJul2026, e, Config{DisableDiff: true})
	if len(res.RecordKeys) == 0 {
		t.Fatal("no parts")
	}
	rc, err := deps.Store.Get(context.Background(), res.RecordKeys[0])
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer func() { _ = rc.Close() }()
	zr, err := gzip.NewReader(rc)
	if err != nil {
		t.Fatalf("part is not gzip: %v", err)
	}
	defer func() { _ = zr.Close() }()
	if _, err := io.ReadAll(zr); err != nil {
		t.Fatalf("read gzip: %v", err)
	}
}

// TestParseSnapshot_editionsSharingAPublishDateBothSurvive is the source-level
// regression test for the part-key collision.
//
// ERCOT partitions by the edition's PublishDate rather than the fetch time, so
// that a replay lands in the same dt= as the original parse. That is right, but
// PublishDate is not unique: the whole pre-mid-2020 GIS archive was uploaded in
// a single backfill and every edition in it carries the same publish
// timestamp. On an archive crawl, then, dozens of editions are dozens of parse
// jobs writing into one partition of each dataset. The batch writer's part
// counter is per-writer and starts at zero, so before parseSnapshot passed a
// discriminator every edition wrote part-0000 and the archive collapsed to
// whichever edition was parsed last.
//
// The assertion is on the object store, not on the returned Result: each parse
// returned its own RecordKeys and RecordCount and reported success, so the
// archive could be lost without a single error being raised.
func TestParseSnapshot_editionsSharingAPublishDateBothSurvive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	deps, _ := testDeps(t, nil)
	c, err := New(Config{DisableDiff: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// The real archive case: two editions of different months uploaded in one
	// backfill, so they share a publish timestamp and therefore a partition.
	loc := time.FixedZone("CDT", -5*60*60)
	backfill := time.Date(2020, 6, 29, 15, 39, 49, 0, loc)
	mkEdition := func(docID string, year int, month time.Month) Edition {
		friendly := "GIS_Report_" + month.String() + "_" + itoa(year)
		return Edition{
			DocID:        docID,
			FriendlyName: friendly,
			ConstructedName: "RPT.00015933.0000000000000000." +
				backfill.Format("20060102") + ".153950829." + friendly + ".xlsx",
			PublishDate:  backfill,
			Period:       Period{Year: year, Month: month},
			Extension:    "xlsx",
			ReportTypeID: ReportTypeID,
		}
	}

	editions := []struct {
		e       Edition
		fixture string
	}{
		{mkEdition("1258020954", 2026, time.June), fixtureJun2026},
		{mkEdition("1258020955", 2026, time.July), fixtureJul2026},
	}

	perEdition := make([]int, len(editions))
	for i, ed := range editions {
		key := putArtifact(t, deps, ed.fixture, ed.e)
		res, err := c.Handle(ctx, snapshotParseJob(ed.e, key, true), deps)
		if err != nil {
			t.Fatalf("parse %s: %v", ed.e.Period, err)
		}
		perEdition[i] = res.RecordCount
		if perEdition[i] == 0 {
			t.Fatalf("edition %s emitted no records; the fixture cannot prove anything", ed.e.Period)
		}
	}

	// Every dataset the two editions have in common must hold one object per
	// parse job, not one object in total.
	datasets := []string{
		DatasetLargeGen, DatasetSmallGen, DatasetInactive,
		DatasetCancellation, DatasetCommissioning,
	}
	var survived int
	for _, ds := range datasets {
		prefix := "records/" + EnvelopeSource + "/" + ds + "/"
		keys, err := deps.Store.List(ctx, prefix)
		if err != nil {
			t.Fatalf("list %s: %v", prefix, err)
		}
		if len(keys) == 0 {
			continue // an edition layout without this sheet writes nothing
		}
		if len(keys) != len(editions) {
			t.Errorf("%s holds %d objects (%v), want %d — one edition overwrote another",
				prefix, len(keys), keys, len(editions))
		}
		// Objects alone are not proof: when two colliding writers emit
		// different part counts the survivor's low-numbered parts overlay the
		// loser's and the partition becomes a blend, so count the records.
		for _, k := range keys {
			rc, err := deps.Store.Get(ctx, k)
			if err != nil {
				t.Fatalf("get %s: %v", k, err)
			}
			body, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatalf("read %s: %v", k, err)
			}
			envs, err := records.ReadBatch(bytes.NewReader(body))
			if err != nil {
				t.Fatalf("ReadBatch %s: %v", k, err)
			}
			survived += len(envs)
		}
	}
	if want := perEdition[0] + perEdition[1]; survived != want {
		t.Errorf("%d records survived, want %d (%d from %s + %d from %s)",
			survived, want,
			perEdition[0], editions[0].e.Period, perEdition[1], editions[1].e.Period)
	}
}
