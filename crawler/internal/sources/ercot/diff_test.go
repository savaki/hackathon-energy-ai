package ercot

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

func p(inr string) ProjectRecord {
	return ProjectRecord{INR: inr, BaseINR: baseINR(inr), SplitSuffix: splitSuffix(inr)}
}

func snap(period Period, pub time.Time, recs ...ProjectRecord) EditionSnapshot {
	m := make(map[string]ProjectRecord, len(recs))
	for _, r := range recs {
		m[r.INR] = r
	}
	return EditionSnapshot{Period: period, PublishDate: pub, Projects: m, Dataset: DatasetLargeGen}
}

var (
	junP = Period{2026, time.June}
	julP = Period{2026, time.July}
	junT = time.Date(2026, 7, 1, 15, 15, 13, 0, time.UTC)
	julT = time.Date(2026, 8, 3, 15, 39, 49, 0, time.UTC)
)

func findChange(changes []ChangeRecord, inr, field string) (ChangeRecord, bool) {
	for _, c := range changes {
		if c.INR == inr && c.Field == field {
			return c, true
		}
	}
	return ChangeRecord{}, false
}

// TestDiff_AppearedAndVanished covers the two existence classes.
func TestDiff_AppearedAndVanished(t *testing.T) {
	t.Parallel()
	stayed := p("25INR0001")
	gone := p("24INR0002")
	gone.ProjectName = "Withdrawn Solar"
	arrived := p("30INR0003")
	arrived.ProjectName = "Brand New BESS"
	arrived.Class = ClassBattery

	changes := Diff(
		snap(junP, junT, stayed, gone),
		snap(julP, julT, stayed, arrived),
	)

	app, ok := findChange(changes, "30INR0003", existenceField)
	if !ok {
		t.Fatal("no appeared record for the new project")
	}
	if app.Class != ClassAppeared {
		t.Errorf("class = %q, want appeared", app.Class)
	}
	if app.OldValue != "" || app.NewValue != "present" {
		t.Errorf("appeared values = (%q -> %q), want ('' -> 'present')", app.OldValue, app.NewValue)
	}
	if app.ProjectName != "Brand New BESS" {
		t.Errorf("appeared record should carry context, got name %q", app.ProjectName)
	}

	van, ok := findChange(changes, "24INR0002", existenceField)
	if !ok {
		t.Fatal("no vanished record for the withdrawn project")
	}
	if van.Class != ClassVanished {
		t.Errorf("class = %q, want vanished", van.Class)
	}
	if van.OldValue != "present" || van.NewValue != "" {
		t.Errorf("vanished values = (%q -> %q), want ('present' -> '')", van.OldValue, van.NewValue)
	}
	if van.ProjectName != "Withdrawn Solar" {
		t.Error("a vanished record must carry the OLDER edition's context, since there is no newer one")
	}

	// A project present and unchanged on both sides emits nothing.
	if _, ok := findChange(changes, "25INR0001", existenceField); ok {
		t.Error("an unchanged project must not emit an existence record")
	}

	// ObservedAt-bearing fields point at the newer edition.
	for _, c := range changes {
		if !c.ToPublishDate.Equal(julT) {
			t.Errorf("ToPublishDate = %v, want the newer edition's %v", c.ToPublishDate, julT)
		}
		if c.FromPeriod != "2026-06" || c.ToPeriod != "2026-07" {
			t.Errorf("periods = %s -> %s", c.FromPeriod, c.ToPeriod)
		}
		if c.RecordType != RecordTypeChange {
			t.Errorf("RecordType = %q, want %q", c.RecordType, RecordTypeChange)
		}
	}
}

// TestDiff_CODSlipAndPullIn covers the headline risk signal and its inverse.
func TestDiff_CODSlipAndPullIn(t *testing.T) {
	t.Parallel()
	before := p("27INR0145")
	before.ProjectedCOD = time.Date(2027, 9, 30, 0, 0, 0, 0, time.UTC)
	after := p("27INR0145")
	after.ProjectedCOD = time.Date(2029, 4, 30, 0, 0, 0, 0, time.UTC)

	pullBefore := p("27INR0584")
	pullBefore.ProjectedCOD = time.Date(2029, 12, 1, 0, 0, 0, 0, time.UTC)
	pullAfter := p("27INR0584")
	pullAfter.ProjectedCOD = time.Date(2028, 12, 1, 0, 0, 0, 0, time.UTC)

	// A COD appearing for the first time is a milestone, not slippage:
	// counting it as a slip would corrupt any cumulative-days figure.
	newBefore := p("28INR0001")
	newAfter := p("28INR0001")
	newAfter.ProjectedCOD = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

	changes := Diff(
		snap(junP, junT, before, pullBefore, newBefore),
		snap(julP, julT, after, pullAfter, newAfter),
	)

	slip, ok := findChange(changes, "27INR0145", "projected_cod")
	if !ok {
		t.Fatal("no COD change emitted")
	}
	if slip.Class != ClassCODSlip {
		t.Errorf("class = %q, want cod_slip", slip.Class)
	}
	if slip.OldValue != "2027-09-30" || slip.NewValue != "2029-04-30" {
		t.Errorf("values = (%q -> %q)", slip.OldValue, slip.NewValue)
	}
	if slip.SlipDays != 578 {
		t.Errorf("SlipDays = %d, want 578", slip.SlipDays)
	}

	pull, ok := findChange(changes, "27INR0584", "projected_cod")
	if !ok {
		t.Fatal("no COD pull-in emitted")
	}
	if pull.Class != ClassCODPullIn {
		t.Errorf("class = %q, want cod_pull_in", pull.Class)
	}
	if pull.SlipDays != -365 {
		t.Errorf("SlipDays = %d, want -365 (a pull-in is negative)", pull.SlipDays)
	}

	first, ok := findChange(changes, "28INR0001", "projected_cod")
	if !ok {
		t.Fatal("no record for a COD appearing for the first time")
	}
	if first.Class != ClassCODSlip {
		// It must NOT be a slip.
	} else {
		t.Error("a COD appearing from blank must not be classified as a slip")
	}
	if first.SlipDays != 0 {
		t.Errorf("SlipDays = %d, want 0 when there is no earlier date to slip from", first.SlipDays)
	}
}

func TestDiff_StatusAdvanceAndCapacityRevision(t *testing.T) {
	t.Parallel()
	before := p("27INR0351")
	before.StudyPhase = "SS Completed, FIS Started, No IA"
	before.CapacityMW, before.CapacityStated = 502.6, true
	after := p("27INR0351")
	after.StudyPhase = "SS Completed, FIS Completed, No IA"
	after.CapacityMW, after.CapacityStated = 499.01, true

	changes := Diff(snap(junP, junT, before), snap(julP, julT, after))

	phase, ok := findChange(changes, "27INR0351", "study_phase")
	if !ok {
		t.Fatal("no study-phase change")
	}
	if phase.Class != ClassStatusAdvance {
		t.Errorf("class = %q, want status_advance", phase.Class)
	}

	cap, ok := findChange(changes, "27INR0351", "capacity_mw")
	if !ok {
		t.Fatal("no capacity change")
	}
	if cap.Class != ClassCapacityRevision {
		t.Errorf("class = %q, want capacity_revision", cap.Class)
	}
	if cap.OldValue != "502.6" || cap.NewValue != "499.01" {
		t.Errorf("values = (%q -> %q)", cap.OldValue, cap.NewValue)
	}
}

// TestDiff_CapacityToZeroAndNegativeIsAChange: zero and negative are real
// values, so a revision to them must be reported, not swallowed.
func TestDiff_CapacityToZeroAndNegativeIsAChange(t *testing.T) {
	t.Parallel()
	before := p("18INR0064")
	before.CapacityMW, before.CapacityStated = 100, true
	toZero := p("18INR0064")
	toZero.CapacityMW, toZero.CapacityStated = 0, true

	changes := Diff(snap(junP, junT, before), snap(julP, julT, toZero))
	c, ok := findChange(changes, "18INR0064", "capacity_mw")
	if !ok {
		t.Fatal("a revision to zero must be reported")
	}
	if c.NewValue != "0" {
		t.Errorf("NewValue = %q, want \"0\"", c.NewValue)
	}

	toNeg := p("18INR0064")
	toNeg.CapacityMW, toNeg.CapacityStated = -7.2, true
	changes = Diff(snap(junP, junT, before), snap(julP, julT, toNeg))
	c, _ = findChange(changes, "18INR0064", "capacity_mw")
	if c.NewValue != "-7.2" {
		t.Errorf("NewValue = %q, want \"-7.2\"", c.NewValue)
	}

	// A blank cell and a stated zero are different facts.
	blank := p("18INR0064")
	blank.CapacityStated = false
	changes = Diff(snap(junP, junT, toZero), snap(julP, julT, blank))
	if c, ok := findChange(changes, "18INR0064", "capacity_mw"); !ok {
		t.Error("0 -> blank must be reported as a change")
	} else if c.OldValue != "0" || c.NewValue != "" {
		t.Errorf("values = (%q -> %q), want (\"0\" -> \"\")", c.OldValue, c.NewValue)
	}
}

// TestDiff_PermitTriStateTransitionsAreVisible: all three states must be
// distinguishable in a diff, or the stage signal is lost.
func TestDiff_PermitTriStateTransitionsAreVisible(t *testing.T) {
	t.Parallel()
	before := p("29INR0068")
	before.Permits.Air = ParsePermit("", true) // required, not obtained
	after := p("29INR0068")
	after.Permits.Air = ParsePermit("05/30/2026", true) // obtained

	changes := Diff(snap(junP, junT, before), snap(julP, julT, after))
	c, ok := findChange(changes, "29INR0068", "air_permit")
	if !ok {
		t.Fatal("obtaining an air permit must be reported")
	}
	if c.Class != ClassMilestoneReached {
		t.Errorf("class = %q, want milestone_reached", c.Class)
	}
	if c.OldValue != "" || c.NewValue != "2026-05-30" {
		t.Errorf("values = (%q -> %q)", c.OldValue, c.NewValue)
	}

	// blank -> Not Required is a real, different transition.
	notReq := p("29INR0068")
	notReq.Permits.Air = ParsePermit("Not Required", true)
	changes = Diff(snap(junP, junT, before), snap(julP, julT, notReq))
	c, ok = findChange(changes, "29INR0068", "air_permit")
	if !ok {
		t.Fatal("blank -> Not Required must be reported")
	}
	if c.NewValue != "Not Required" {
		t.Errorf("NewValue = %q, want \"Not Required\" — the tri-state must survive the diff", c.NewValue)
	}
}

// TestDiff_ChangeIndicatorsColumnIsNotDiffed: it is ERCOT's own churn column
// and differed on 292 rows against 122 real COD moves in the live June-to-July
// 2026 pair.
func TestDiff_ChangeIndicatorsColumnIsNotDiffed(t *testing.T) {
	t.Parallel()
	before := p("25INR0001")
	before.ChangeIndicators = "COD"
	after := p("25INR0001")
	after.ChangeIndicators = "COD, MW"

	changes := Diff(snap(junP, junT, before), snap(julP, julT, after))
	if len(changes) != 0 {
		t.Errorf("expected no changes, got %d: %v", len(changes), changes)
	}
}

// TestDiff_IsDeterministic: identical input must produce identical output in
// identical order, or the batch objects are not byte-stable and a re-run
// duplicates instead of upserting.
func TestDiff_IsDeterministic(t *testing.T) {
	t.Parallel()
	var from, to []ProjectRecord
	for _, inr := range []string{"25INR0009", "24INR0002", "30INR0003", "27INR0145", "22INR0100"} {
		a := p(inr)
		a.StudyPhase = "SS Started, FIS Started, No IA"
		a.CapacityMW, a.CapacityStated = 100, true
		b := p(inr)
		b.StudyPhase = "SS Completed, FIS Started, No IA"
		b.CapacityMW, b.CapacityStated = 150, true
		from = append(from, a)
		to = append(to, b)
	}
	first := Diff(snap(junP, junT, from...), snap(julP, julT, to...))
	for i := 0; i < 20; i++ {
		again := Diff(snap(junP, junT, from...), snap(julP, julT, to...))
		if len(again) != len(first) {
			t.Fatalf("run %d produced %d changes, first produced %d", i, len(again), len(first))
		}
		for j := range first {
			if again[j] != first[j] {
				t.Fatalf("run %d differs at %d: %v vs %v", i, j, again[j], first[j])
			}
		}
	}
	// Ordered by INR then by the fixed field order.
	for i := 1; i < len(first); i++ {
		if first[i].INR < first[i-1].INR {
			t.Errorf("changes are not sorted by INR: %s after %s", first[i].INR, first[i-1].INR)
		}
	}
}

// TestSummarizeCODSlips is the "repeated slippage is itself signal"
// requirement: slip count and cumulative days must be derivable from the
// emitted records alone.
func TestSummarizeCODSlips(t *testing.T) {
	t.Parallel()
	mk := func(inr, from, to, oldV, newV string, days int, class ChangeClass) ChangeRecord {
		return ChangeRecord{
			INR: inr, Field: "projected_cod", Class: class,
			FromPeriod: from, ToPeriod: to,
			OldValue: oldV, NewValue: newV, SlipDays: days,
		}
	}
	changes := []ChangeRecord{
		// A chronic slipper: three slips totalling 900 days.
		mk("27INR0145", "2026-01", "2026-02", "2027-01-01", "2027-07-01", 181, ClassCODSlip),
		mk("27INR0145", "2026-04", "2026-05", "2027-07-01", "2028-01-01", 184, ClassCODSlip),
		mk("27INR0145", "2026-06", "2026-07", "2028-01-01", "2029-06-19", 535, ClassCODSlip),
		// One slip and one pull-in: net movement is smaller than gross.
		mk("25INR0139", "2026-05", "2026-06", "2028-01-01", "2028-04-01", 91, ClassCODSlip),
		mk("25INR0139", "2026-06", "2026-07", "2028-04-01", "2028-03-01", -31, ClassCODPullIn),
		// Not a COD change: must be ignored.
		{INR: "99INR9999", Field: "capacity_mw", Class: ClassCapacityRevision, SlipDays: 0},
	}

	got := SummarizeCODSlips(changes)
	if len(got) != 2 {
		t.Fatalf("got %d summaries, want 2: %+v", len(got), got)
	}
	// Sorted by cumulative slip descending: the chronic slipper leads.
	if got[0].INR != "27INR0145" {
		t.Errorf("first summary = %s, want the worst slipper 27INR0145", got[0].INR)
	}
	if got[0].SlipCount != 3 {
		t.Errorf("SlipCount = %d, want 3", got[0].SlipCount)
	}
	if got[0].TotalSlipDays != 900 {
		t.Errorf("TotalSlipDays = %d, want 900", got[0].TotalSlipDays)
	}
	if got[0].CumulativeSlipDays != 900 {
		t.Errorf("CumulativeSlipDays = %d, want 900", got[0].CumulativeSlipDays)
	}
	if got[0].OriginalCOD != "2027-01-01" || got[0].LatestCOD != "2029-06-19" {
		t.Errorf("COD span = %q -> %q, want 2027-01-01 -> 2029-06-19", got[0].OriginalCOD, got[0].LatestCOD)
	}
	if got[0].FirstObserved != "2026-02" || got[0].LastObserved != "2026-07" {
		t.Errorf("observed span = %s -> %s", got[0].FirstObserved, got[0].LastObserved)
	}

	if got[1].INR != "25INR0139" {
		t.Fatalf("second summary = %s", got[1].INR)
	}
	if got[1].SlipCount != 1 || got[1].PullInCount != 1 {
		t.Errorf("counts = slip %d pull-in %d, want 1 and 1", got[1].SlipCount, got[1].PullInCount)
	}
	if got[1].TotalSlipDays != 91 {
		t.Errorf("TotalSlipDays = %d, want 91 (gross slippage ignores pull-ins)", got[1].TotalSlipDays)
	}
	if got[1].CumulativeSlipDays != 60 {
		t.Errorf("CumulativeSlipDays = %d, want 60 (net movement)", got[1].CumulativeSlipDays)
	}

	// Order-independent.
	rev := make([]ChangeRecord, len(changes))
	for i := range changes {
		rev[i] = changes[len(changes)-1-i]
	}
	revGot := SummarizeCODSlips(rev)
	if len(revGot) != len(got) || revGot[0] != got[0] || revGot[1] != got[1] {
		t.Error("SummarizeCODSlips must not depend on input order")
	}
}

// TestParseDiff_RealMonthOverMonthEditions runs the whole diff job over two
// consecutive genuine ERCOT workbooks.
func TestParseDiff_RealMonthOverMonthEditions(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	jun := edition(t, "1245185620", 2026, time.June, 1)
	jul := edition(t, "1258020955", 2026, time.July, 3)
	junKey := putArtifact(t, deps, fixtureJun2026, jun)
	julKey := putArtifact(t, deps, fixtureJul2026, jul)

	c, _ := New(Config{})
	ctx := context.Background()

	job := diffJob(
		editionRef{Key: junKey, Period: jun.Period, PublishDate: jun.PublishDate},
		editionRef{Key: julKey, Period: jul.Period, PublishDate: jul.PublishDate},
	)
	res, err := c.Handle(ctx, job, deps)
	if err != nil {
		t.Fatalf("diff: %v", err)
	}
	if res.RecordCount == 0 {
		t.Fatal("two consecutive real editions produced no changes at all")
	}

	byDataset := readAllRecords(t, deps, res.RecordKeys)
	envs := byDataset[DatasetChange]
	if len(envs) == 0 {
		t.Fatal("no gis_change records")
	}

	classes := map[ChangeClass]int{}
	seenID := map[string]int{}
	for _, env := range envs {
		var ch ChangeRecord
		payloadInto(t, env, &ch)
		classes[ch.Class]++
		seenID[env.RecordID]++

		// ObservedAt must be the LATER edition's publish date.
		if !env.ObservedAt.Equal(jul.PublishDate.UTC()) {
			t.Fatalf("ObservedAt = %v, want the later edition's PublishDate %v",
				env.ObservedAt, jul.PublishDate.UTC())
		}
		if ch.RecordType != RecordTypeChange {
			t.Errorf("RecordType = %q, want %q", ch.RecordType, RecordTypeChange)
		}
		if ch.FromPeriod != "2026-06" || ch.ToPeriod != "2026-07" {
			t.Errorf("periods = %s -> %s", ch.FromPeriod, ch.ToPeriod)
		}
		if ch.OldValue == ch.NewValue {
			t.Errorf("%s %s: a change record with identical values", ch.INR, ch.Field)
		}
		if !IsINR(ch.INR) {
			t.Errorf("change record for a non-INR %q", ch.INR)
		}
	}
	for id, n := range seenID {
		if n != 1 {
			t.Errorf("RecordID %s emitted %d times", id, n)
		}
	}

	t.Logf("real June->July 2026 diff: %d changes across %d classes", len(envs), len(classes))
	for _, want := range []ChangeClass{ClassAppeared, ClassVanished, ClassCODSlip} {
		if classes[want] == 0 {
			t.Errorf("no %q changes found between two real consecutive editions", want)
		}
	}

	// Cumulative slippage must be derivable from the emitted records alone.
	var all []ChangeRecord
	for _, env := range envs {
		var ch ChangeRecord
		payloadInto(t, env, &ch)
		all = append(all, ch)
	}
	summaries := SummarizeCODSlips(all)
	if len(summaries) == 0 {
		t.Error("no COD slip summaries derivable from the change records")
	}
	for _, s := range summaries {
		if s.SlipCount == 0 && s.PullInCount == 0 {
			t.Errorf("summary for %s has no movement", s.INR)
		}
	}
}

// TestParseDiff_IsIdempotent: re-running the same diff job must produce
// identical RecordIDs and byte-identical objects.
func TestParseDiff_IsIdempotent(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	jun := edition(t, "1245185620", 2026, time.June, 1)
	jul := edition(t, "1258020955", 2026, time.July, 3)
	junKey := putArtifact(t, deps, fixtureJun2026, jun)
	julKey := putArtifact(t, deps, fixtureJul2026, jul)

	c, _ := New(Config{})
	ctx := context.Background()
	job := diffJob(
		editionRef{Key: junKey, Period: jun.Period, PublishDate: jun.PublishDate},
		editionRef{Key: julKey, Period: jul.Period, PublishDate: jul.PublishDate},
	)

	first, err := c.Handle(ctx, job, deps)
	if err != nil {
		t.Fatalf("first diff: %v", err)
	}
	firstBytes := snapshotObjects(t, deps, first.RecordKeys)

	second, err := c.Handle(ctx, job, deps)
	if err != nil {
		t.Fatalf("second diff: %v", err)
	}
	secondBytes := snapshotObjects(t, deps, second.RecordKeys)

	if first.RecordCount != second.RecordCount {
		t.Errorf("change counts differ: %d then %d", first.RecordCount, second.RecordCount)
	}
	if len(first.RecordKeys) != len(second.RecordKeys) {
		t.Fatalf("part counts differ")
	}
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
	if len(recordIDs(t, deps, first.RecordKeys)) != first.RecordCount {
		t.Error("duplicate RecordIDs within one diff run")
	}
}

func TestParseDiff_RejectsReversedOrSelfComparison(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	jun := edition(t, "1245185620", 2026, time.June, 1)
	jul := edition(t, "1258020955", 2026, time.July, 3)
	junKey := putArtifact(t, deps, fixtureJun2026, jun)
	julKey := putArtifact(t, deps, fixtureJul2026, jul)
	c, _ := New(Config{})
	ctx := context.Background()

	// Reversed: the older edition must come first.
	rev := diffJob(
		editionRef{Key: julKey, Period: jul.Period, PublishDate: jul.PublishDate},
		editionRef{Key: junKey, Period: jun.Period, PublishDate: jun.PublishDate},
	)
	if _, err := c.Handle(ctx, rev, deps); err == nil {
		t.Error("a reversed diff should be refused")
	} else if !strings.Contains(err.Error(), "older edition first") {
		t.Errorf("err = %v, want it to explain the ordering", err)
	}

	// An edition compared with itself.
	self := diffJob(
		editionRef{Key: julKey, Period: jul.Period, PublishDate: jul.PublishDate},
		editionRef{Key: julKey, Period: jul.Period, PublishDate: jul.PublishDate},
	)
	if _, err := c.Handle(ctx, self, deps); err == nil {
		t.Error("a self-comparison should be refused")
	}
}

func TestParseDiff_RequiresBothKeys(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	c, _ := New(Config{})
	_, err := c.Handle(context.Background(), core.Job{
		Kind:   core.KindParse,
		Params: map[string]string{ParamMode: ModeDiff},
	}, deps)
	if err == nil || !strings.Contains(err.Error(), ParamFromKey) {
		t.Errorf("err = %v, want an error naming the missing param", err)
	}
}

// TestDiff_LegacyToModernLayoutDoesNotExplode: the archive spans a layout
// change, so an adjacent pair will one day straddle it.
func TestDiff_LegacyToModernLayoutDoesNotExplode(t *testing.T) {
	t.Parallel()
	deps, _ := testDeps(t, nil)
	old := edition(t, "721696919", 2018, time.December, 29)
	recent := edition(t, "1245185620", 2026, time.June, 1)
	oldKey := putArtifact(t, deps, fixtureLegacy, old)
	newKey := putArtifact(t, deps, fixtureJun2026, recent)

	c, _ := New(Config{})
	res, err := c.Handle(context.Background(), diffJob(
		editionRef{Key: oldKey, Period: old.Period, PublishDate: old.PublishDate},
		editionRef{Key: newKey, Period: recent.Period, PublishDate: recent.PublishDate},
	), deps)
	if err != nil {
		t.Fatalf("diff across the layout change: %v", err)
	}
	if res.RecordCount == 0 {
		t.Error("expected changes across an eight-year gap")
	}
	// The legacy edition has no small-gen sheet; that must be skipped, not fatal.
}
