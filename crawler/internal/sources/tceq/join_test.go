package tceq_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/sources/tceq"
)

// fixtureInputs loads the NSR and permit-search fixtures as typed slices.
func fixtureInputs(t *testing.T) ([]tceq.NSRApplication, []tceq.PermitSearchRecord) {
	t.Helper()
	apps, _, _ := parseNSRFixture(t, "nsr_unit8340.txt", nil)
	ps, _, err := tceq.DecodePermitSearch(readFixture(t, "permitsearch_page0.json"))
	if err != nil {
		t.Fatalf("DecodePermitSearch: %v", err)
	}
	return apps, ps
}

func TestJoin_oneRNMatchingThreePermitRows(t *testing.T) {
	t.Parallel()
	apps, ps := fixtureInputs(t)
	links := tceq.Join(apps, ps)

	var matched int
	for _, l := range links {
		if l.Application.RN != "RN112247101" {
			continue
		}
		matched++
		if l.MatchedBy != tceq.MatchRN {
			t.Errorf("permit %s: MatchedBy = %q, want rn", l.Application.PermitNumber, l.MatchedBy)
		}
		if l.Unmatched {
			t.Errorf("permit %s: Unmatched = true despite an RN match", l.Application.PermitNumber)
		}
		// One RN carries three permit rows in the live API. Collapsing them to
		// the first would silently discard two authorisations.
		if len(l.Matches) != 3 {
			t.Errorf("permit %s: %d matches, want 3", l.Application.PermitNumber, len(l.Matches))
		}
		if !l.HasCoordinates {
			t.Errorf("permit %s: no coordinates propagated from the match", l.Application.PermitNumber)
		}
		if l.Latitude == 0 || l.Longitude == 0 {
			t.Errorf("permit %s: lat/long = %v,%v", l.Application.PermitNumber, l.Latitude, l.Longitude)
		}
		if l.JoinKey != "RN112247101" {
			t.Errorf("JoinKey = %q, want RN112247101", l.JoinKey)
		}
	}
	if matched != 3 {
		t.Errorf("%d NSR rows carry RN112247101, want 3", matched)
	}
}

func TestJoin_unmatchedApplicationIsStillEmitted(t *testing.T) {
	t.Parallel()
	apps, ps := fixtureInputs(t)
	links := tceq.Join(apps, ps)

	// Every application must survive the join. A project we cannot geocode is
	// still a project we know about; dropping it understates the pipeline.
	if len(links) != len(apps) {
		t.Fatalf("Join returned %d links for %d applications", len(links), len(apps))
	}

	var found bool
	for _, l := range links {
		if l.Application.PermitNumber != "173044" { // the row with a NAME, no RN
			continue
		}
		found = true
		if l.MatchedBy != tceq.MatchNone {
			t.Errorf("MatchedBy = %q, want none", l.MatchedBy)
		}
		if !l.Unmatched {
			t.Error("Unmatched = false for a row with no RN")
		}
		if len(l.Matches) != 0 {
			t.Errorf("%d matches for an unmatched row", len(l.Matches))
		}
		if l.HasCoordinates {
			t.Error("HasCoordinates = true with no match")
		}
	}
	if !found {
		t.Error("the RN-less application was dropped from the join")
	}
}

func TestJoin_isOrderIndependentAndIdempotent(t *testing.T) {
	t.Parallel()
	apps, ps := fixtureInputs(t)

	reversed := make([]tceq.PermitSearchRecord, len(ps))
	for i, r := range ps {
		reversed[len(ps)-1-i] = r
	}

	a := tceq.Join(apps, ps)
	b := tceq.Join(apps, reversed)
	if len(a) != len(b) {
		t.Fatalf("link counts differ: %d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i].MatchedBy != b[i].MatchedBy || len(a[i].Matches) != len(b[i].Matches) {
			t.Errorf("link %d differs when input order is reversed", i)
		}
		// Matches are sorted, so a reversed input must produce the identical
		// slice — otherwise the ContentHash and RecordID would flap per run.
		for j := range a[i].Matches {
			if a[i].Matches[j].AddnID != b[i].Matches[j].AddnID {
				t.Errorf("link %d match %d: AddnID %d vs %d — matches are not deterministically ordered",
					i, j, a[i].Matches[j].AddnID, b[i].Matches[j].AddnID)
			}
		}
		if a[i].Latitude != b[i].Latitude || a[i].Longitude != b[i].Longitude {
			t.Errorf("link %d: coordinates differ with input order", i)
		}
	}
}

func TestJoin_normalisesKeyCaseAndPadding(t *testing.T) {
	t.Parallel()
	apps := []tceq.NSRApplication{
		{PermitNumber: "P1", RN: " rn112247101 "},
		{PermitNumber: "P2", RN: "RN112247101"},
	}
	ps := []tceq.PermitSearchRecord{
		{AddnID: 1, RegNumber: "RN112247101", Latitude: 32.5, Longitude: -99.5},
	}
	for _, l := range tceq.Join(apps, ps) {
		if l.MatchedBy != tceq.MatchRN {
			t.Errorf("permit %s: MatchedBy = %q, want rn — the key must be normalised",
				l.Application.PermitNumber, l.MatchedBy)
		}
	}
}

func TestJoin_cnFallbackLeg(t *testing.T) {
	t.Parallel()
	// The CN leg is inert against live data (opCnNumber is null everywhere),
	// but it must work the day TCEQ populates the field.
	apps := []tceq.NSRApplication{{PermitNumber: "P1", CNNumber: "CN606141234"}} // no RN
	ps := []tceq.PermitSearchRecord{
		{AddnID: 7, RegNumber: "RN999999999", OpCnNumber: "CN606141234", Latitude: 30, Longitude: -97},
	}
	links := tceq.Join(apps, ps)
	if len(links) != 1 {
		t.Fatalf("got %d links", len(links))
	}
	if links[0].MatchedBy != tceq.MatchCN {
		t.Errorf("MatchedBy = %q, want cn", links[0].MatchedBy)
	}
	if !links[0].HasCoordinates {
		t.Error("coordinates were not propagated through the CN leg")
	}
}

func TestJoin_rnLegWinsOverCN(t *testing.T) {
	t.Parallel()
	apps := []tceq.NSRApplication{{PermitNumber: "P1", RN: "RN111111111", CNNumber: "CN2"}}
	ps := []tceq.PermitSearchRecord{
		{AddnID: 1, RegNumber: "RN111111111", Latitude: 31, Longitude: -98},
		{AddnID: 2, RegNumber: "RN222222222", OpCnNumber: "CN2", Latitude: 32, Longitude: -99},
	}
	links := tceq.Join(apps, ps)
	if links[0].MatchedBy != tceq.MatchRN {
		t.Errorf("MatchedBy = %q, want rn to take precedence", links[0].MatchedBy)
	}
	if links[0].Latitude != 31 {
		t.Errorf("Latitude = %v, want the RN match's 31", links[0].Latitude)
	}
}

func TestJoin_coordinatesComeFromTheFirstGeocodedMatch(t *testing.T) {
	t.Parallel()
	apps := []tceq.NSRApplication{{PermitNumber: "P1", RN: "RN111111111"}}
	ps := []tceq.PermitSearchRecord{
		{AddnID: 1, RegNumber: "RN111111111"}, // no coordinates
		{AddnID: 2, RegNumber: "RN111111111", Latitude: 30.5, Longitude: -97.5},
	}
	l := tceq.Join(apps, ps)[0]
	if !l.HasCoordinates || l.Latitude != 30.5 {
		t.Errorf("lat = %v, hasCoords = %v; want the geocoded match to win over the blank one",
			l.Latitude, l.HasCoordinates)
	}
}

func TestJoin_zeroZeroIsNotCoordinates(t *testing.T) {
	t.Parallel()
	apps := []tceq.NSRApplication{{PermitNumber: "P1", RN: "RN111111111"}}
	ps := []tceq.PermitSearchRecord{{AddnID: 1, RegNumber: "RN111111111", Latitude: 0, Longitude: 0}}
	l := tceq.Join(apps, ps)[0]
	if l.HasCoordinates {
		t.Error("HasCoordinates = true at 0,0 — that is a missing value, not the Gulf of Guinea")
	}
	if l.MatchedBy != tceq.MatchRN {
		t.Errorf("MatchedBy = %q; the record still matched, it just is not geocoded", l.MatchedBy)
	}
}

func TestJoin_emptyInputs(t *testing.T) {
	t.Parallel()
	if got := tceq.Join(nil, nil); len(got) != 0 {
		t.Errorf("Join(nil, nil) = %v", got)
	}
	apps := []tceq.NSRApplication{{PermitNumber: "P1", RN: "RN111111111"}}
	links := tceq.Join(apps, nil)
	if len(links) != 1 || !links[0].Unmatched {
		t.Errorf("Join with no permit-search records = %+v, want one unmatched link", links)
	}
}

func TestJoin_blankKeysDoNotMatchEachOther(t *testing.T) {
	t.Parallel()
	// Two records with no RN must not join to each other on the empty string.
	apps := []tceq.NSRApplication{{PermitNumber: "P1", RN: "", CNNumber: ""}}
	ps := []tceq.PermitSearchRecord{{AddnID: 1, RegNumber: "", OpCnNumber: ""}}
	l := tceq.Join(apps, ps)[0]
	if !l.Unmatched {
		t.Errorf("MatchedBy = %q; an empty key must never match", l.MatchedBy)
	}
}

func TestStats_partitionsEveryLink(t *testing.T) {
	t.Parallel()
	apps, ps := fixtureInputs(t)
	links := tceq.Join(apps, ps)
	st := tceq.Stats(links)

	if st.Applications != len(links) {
		t.Errorf("Applications = %d, want %d", st.Applications, len(links))
	}
	if got := st.MatchedRN + st.MatchedCN + st.Unmatched; got != st.Applications {
		t.Errorf("partition sums to %d, want %d", got, st.Applications)
	}
	if st.MatchedRN == 0 {
		t.Error("MatchedRN = 0; the fixtures share RN112247101")
	}
	if st.Geocoded == 0 {
		t.Error("Geocoded = 0")
	}
	if st.Geocoded > st.Applications {
		t.Errorf("Geocoded %d exceeds Applications %d", st.Geocoded, st.Applications)
	}
}

func TestWriteLinked_emitsRecordsWithProvenanceAndFilingDate(t *testing.T) {
	t.Parallel()
	apps, ps := fixtureInputs(t)
	links := tceq.Join(apps, ps)
	store := newMemStore()
	log := &capturingLogger{}

	res, err := tceq.WriteLinked(context.Background(), links, tceq.LinkOptions{
		Store:       store,
		Log:         log,
		SourceURL:   "https://www2.tceq.texas.gov/airperm/index.cfm",
		ArtifactKey: "raw/tceq/nsr/2026/08/06/aaa111-nsr.txt",
		FetchedAt:   testTime,
	})
	if err != nil {
		t.Fatalf("WriteLinked: %v", err)
	}
	if res.RecordCount != len(links) {
		t.Errorf("RecordCount = %d, want %d", res.RecordCount, len(links))
	}
	if !strings.Contains(res.Notes, "matched by RN") {
		t.Errorf("Notes = %q", res.Notes)
	}

	envs := store.recordsUnder(t, "records/tceq/linked_project/")
	if len(envs) != len(links) {
		t.Fatalf("wrote %d envelopes for %d links", len(envs), len(links))
	}
	ids := map[string]bool{}
	for _, e := range envs {
		if e.Dataset != "linked_project" {
			t.Errorf("Dataset = %q", e.Dataset)
		}
		if e.SourceURL == "" || e.FetchedAt.IsZero() || e.ContentHash == "" {
			t.Errorf("envelope is missing provenance: %+v", e)
		}
		if ids[e.RecordID] {
			t.Errorf("duplicate RecordID %s", e.RecordID)
		}
		ids[e.RecordID] = true

		// ObservedAt must be the NSR filing date, never the affiliation date.
		var l tceq.LinkedProject
		remarshal(t, e.Payload, &l)
		if !l.Application.ReceivedDate.IsZero() && !e.ObservedAt.Equal(l.Application.ReceivedDate.UTC()) {
			t.Errorf("ObservedAt = %v, want the NSR received date %v", e.ObservedAt, l.Application.ReceivedDate)
		}
	}
	if log.contains("CN fallback leg matched") {
		t.Error("the CN leg reported a match against live fixtures where opCnNumber is null")
	}
}

func TestWriteLinked_idempotentRecordIDs(t *testing.T) {
	t.Parallel()
	apps, ps := fixtureInputs(t)
	run := func() []string {
		store := newMemStore()
		if _, err := tceq.WriteLinked(context.Background(), tceq.Join(apps, ps), tceq.LinkOptions{
			Store: store, SourceURL: "https://example.test/nsr", FetchedAt: testTime,
			ArtifactKey: "raw/tceq/nsr/2026/08/06/aaa111-nsr.txt",
		}); err != nil {
			t.Fatalf("WriteLinked: %v", err)
		}
		var ids []string
		for _, e := range store.recordsUnder(t, "records/tceq/linked_project/") {
			ids = append(ids, e.RecordID)
		}
		return ids
	}
	a, b := run(), run()
	for i := range a {
		if a[i] != b[i] {
			t.Errorf("RecordID[%d] not reproducible: %s vs %s", i, a[i], b[i])
		}
	}
}

func TestWriteLinked_warnsOnUnmatched(t *testing.T) {
	t.Parallel()
	log := &capturingLogger{}
	links := tceq.Join([]tceq.NSRApplication{
		{PermitNumber: "P1", ReceivedDate: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)},
	}, nil)
	if _, err := tceq.WriteLinked(context.Background(), links, tceq.LinkOptions{
		Store: newMemStore(), Log: log, SourceURL: "https://example.test/nsr", FetchedAt: testTime,
		ArtifactKey: "raw/tceq/nsr/2026/08/06/aaa111-nsr.txt",
	}); err != nil {
		t.Fatalf("WriteLinked: %v", err)
	}
	if !log.contains("no permit-search match") {
		t.Error("unmatched applications were not warned about")
	}
}

// TestWriteLinked_requiresAnArtifactKey pins the guard on the one call site in
// the tree where an empty part discriminator was still reachable.
//
// linked_project is a derived dataset, so there is no single artifact it came
// from and the field is weak provenance — but it is also what becomes the batch
// writer's part discriminator. Left empty, two joins into one dt= partition
// would both write part-0000 and the second would erase the first with no
// error. Refusing the call is the only option that cannot be introduced by
// forgetting a field.
func TestWriteLinked_requiresAnArtifactKey(t *testing.T) {
	t.Parallel()
	links := tceq.Join([]tceq.NSRApplication{{PermitNumber: "P1"}}, nil)
	_, err := tceq.WriteLinked(context.Background(), links, tceq.LinkOptions{
		Store: newMemStore(), SourceURL: "https://example.test/nsr", FetchedAt: testTime,
	})
	if err == nil {
		t.Fatal("WriteLinked accepted an empty ArtifactKey; two joins in one partition would collide")
	}
	if !strings.Contains(err.Error(), "ArtifactKey") {
		t.Errorf("error does not name the missing field: %v", err)
	}
}

// TestWriteLinked_twoJoinsInOnePartitionBothSurvive is the collision regression
// test for this call site: two joins sharing a dt= partition must produce two
// objects, not one. Asserted on the object store, because both calls return
// their own keys and their own count and both report success.
func TestWriteLinked_twoJoinsInOnePartitionBothSurvive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newMemStore()

	joins := []struct{ permit, artifactKey string }{
		{"P1", "raw/tceq/nsr/2026/08/06/aaa111-unit8340.txt"},
		{"P2", "raw/tceq/nsr/2026/08/06/bbb222-unit9120.txt"},
	}
	total := 0
	for _, j := range joins {
		res, err := tceq.WriteLinked(ctx,
			tceq.Join([]tceq.NSRApplication{{PermitNumber: j.permit}}, nil),
			tceq.LinkOptions{
				Store: store, SourceURL: "https://example.test/nsr",
				ArtifactKey: j.artifactKey, FetchedAt: testTime,
			})
		if err != nil {
			t.Fatalf("WriteLinked(%s): %v", j.permit, err)
		}
		if res.RecordCount == 0 {
			t.Fatalf("join %s emitted no records", j.permit)
		}
		total += res.RecordCount
	}

	prefix := "records/tceq/" + tceq.LinkedDataset + "/"
	keys, err := store.List(ctx, prefix)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(keys) != len(joins) {
		t.Fatalf("store holds %d objects under %s (%v), want %d — one join overwrote another",
			len(keys), prefix, keys, len(joins))
	}
	if got := len(store.recordsUnder(t, prefix)); got != total {
		t.Errorf("%d records survived, want %d", got, total)
	}
}
