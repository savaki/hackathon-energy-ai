package ferc_test

import (
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/ferc"
)

// exportFixtures are the five bulk exports, keyed by this package's stable
// dataset keys.
//
// They are synthesised to the column lists in docs/SOURCES.md rather than
// captured live: as of 2026-08-05 every bulk-download path under
// api.data.ferc.gov/v1/ requires an API key, so the real bytes could not be
// obtained. The column names, not the values, are the part that must match
// reality — see NOTES-federal.md.
func exportFixtures(t *testing.T) map[string][]byte {
	t.Helper()
	return map[string][]byte{
		ferc.SpecForm556Direct.Key:          readFixture(t, "form556_direct_ownership.csv"),
		ferc.SpecForm556Upstream.Key:        readFixture(t, "form556_upstream_ownership.csv"),
		ferc.SpecMBREntitiesToEntities.Key:  readFixture(t, "mbr_entities_to_entities.csv"),
		ferc.SpecMBREntitiesToGenAssets.Key: readFixture(t, "mbr_entities_to_gen_assets.csv"),
	}
}

func parse(t *testing.T, key, file string) *ferc.ParseResult {
	t.Helper()
	res, err := ferc.ParseDataset(key, readFixture(t, file))
	if err != nil {
		t.Fatalf("ParseDataset(%s) error = %v", key, err)
	}
	return res
}

// TestMBREdges_carryNoWeightEver is the requirement that MBR publishes no
// ownership percentages. Verified against the Order 860 data dictionary: the
// MBR datasets are edges only. Inventing a weight — including the tempting
// zero, or an even split across siblings — would let a consumer's sum-to-100
// check pass on entirely fabricated data.
func TestMBREdges_carryNoWeightEver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ key, file string }{
		{ferc.SpecMBREntitiesToEntities.Key, "mbr_entities_to_entities.csv"},
		{ferc.SpecMBREntitiesToGenAssets.Key, "mbr_entities_to_gen_assets.csv"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Parallel()
			res := parse(t, tc.key, tc.file)
			if len(res.Edges) == 0 {
				t.Fatal("no edges parsed")
			}
			for _, e := range res.Edges {
				if e.PercentEquity != nil {
					t.Errorf("MBR edge %s -> %s carries a weight of %v; MBR publishes none",
						e.Owner, e.Owned, *e.PercentEquity)
				}
				if e.Weighted {
					t.Errorf("MBR edge %s -> %s claims Weighted; the regime has no weights", e.Owner, e.Owned)
				}
				if e.Regime != ferc.RegimeMBR {
					t.Errorf("edge regime = %q, want mbr", e.Regime)
				}
				if e.Coverage.Weighted {
					t.Errorf("MBR coverage claims Weighted")
				}
			}
		})
	}
}

// TestMBRGenAssets_amountIsCapacityNotEquity guards the specific mistake that
// would produce a weight out of nowhere: the Amount column is megawatts.
func TestMBRGenAssets_amountIsCapacityNotEquity(t *testing.T) {
	t.Parallel()
	res := parse(t, ferc.SpecMBREntitiesToGenAssets.Key, "mbr_entities_to_gen_assets.csv")
	for _, e := range res.Edges {
		if e.PercentEquity != nil {
			t.Fatalf("edge for plant %s has a percent equity of %v; Amount is capacity in MW",
				e.EIAPlantCode, *e.PercentEquity)
		}
	}
	// The fixture's first row has Amount 152.7, which would be an impossible
	// percentage and must not have been mapped as one.
	if len(res.Edges) == 0 {
		t.Fatal("no edges")
	}
}

func TestForm556Edges_carryWeightsAndTheCoverageBoundary(t *testing.T) {
	t.Parallel()
	res := parse(t, ferc.SpecForm556Direct.Key, "form556_direct_ownership.csv")
	if len(res.Edges) == 0 {
		t.Fatal("no edges")
	}
	var weighted, unweighted int
	for _, e := range res.Edges {
		if e.Regime != ferc.RegimeForm556 {
			t.Errorf("edge regime = %q, want form556", e.Regime)
		}
		if !e.Weighted {
			t.Errorf("a Form 556 edge must claim Weighted even when the filer left the value blank")
		}
		if e.PercentEquity == nil {
			unweighted++
		} else {
			weighted++
			if *e.PercentEquity < 0 || *e.PercentEquity > 100 {
				t.Errorf("percent equity %v out of range", *e.PercentEquity)
			}
		}

		// The coverage boundary must be in the data, not only in the docs.
		cov := e.Coverage
		if cov.Regime != ferc.RegimeForm556 || !cov.Weighted {
			t.Errorf("bad coverage: %+v", cov)
		}
		limits := strings.ToLower(strings.Join(cov.Limits, " | "))
		for _, must := range []string{"qualifying facilit", "market-based rates files no form 556", "financial sponsors"} {
			if !strings.Contains(limits, must) {
				t.Errorf("coverage limits omit %q: %s", must, limits)
			}
		}
		if !strings.Contains(strings.ToLower(cov.ReportingThreshold), "10%") ||
			!strings.Contains(strings.ToLower(cov.ReportingThreshold), "holding company") {
			t.Errorf("the line 5b threshold is not stated in the data: %q", cov.ReportingThreshold)
		}
	}
	if weighted == 0 {
		t.Error("no weighted Form 556 edge; the fixture should contain some")
	}
	// Percent_Equity is frequently null in the real data; the pointer must
	// distinguish that from zero.
	if unweighted == 0 {
		t.Error("no null-percentage Form 556 edge; that case is common live and must be exercised")
	}
}

// TestUpstreamChain_multiHopWalkBySequence is the multi-hop requirement: one
// Form 556 filing declares its whole chain as flat rows, and only the Sequence
// column recovers the order.
func TestUpstreamChain_multiHopWalkBySequence(t *testing.T) {
	t.Parallel()
	res := parse(t, ferc.SpecForm556Upstream.Key, "form556_upstream_ownership.csv")
	chain := ferc.ChainFromUpstreamSequence(res.Edges)
	if len(chain) == 0 {
		t.Fatal("no upstream edges")
	}

	// Rows for one docket must come back in Sequence order regardless of file
	// order, and dockets must not interleave.
	var lastDocket string
	var lastSeq int
	for _, e := range chain {
		if e.Kind != ferc.EdgeUpstreamOwnership {
			t.Errorf("ChainFromUpstreamSequence returned a %q edge", e.Kind)
		}
		if e.DocketNumber != lastDocket {
			lastDocket, lastSeq = e.DocketNumber, 0
		}
		if e.Sequence < lastSeq {
			t.Errorf("docket %s: sequence went backwards, %d after %d", e.DocketNumber, e.Sequence, lastSeq)
		}
		lastSeq = e.Sequence
	}

	// The three-hop chain the fixture declares for QF23-1234-000.
	var got []string
	for _, e := range chain {
		if e.DocketNumber == "QF23-1234-000" {
			got = append(got, e.Owner)
		}
	}
	want := []string{"Blue Ridge Renewables, L.L.C.", "Meridian Infrastructure Partners LP", "Meridian Global Holdings Inc."}
	if len(got) != len(want) {
		t.Fatalf("chain = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("chain[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestGraph_resolvesAnSPVToItsUltimateParent is the headline capability.
func TestGraph_resolvesAnSPVToItsUltimateParent(t *testing.T) {
	t.Parallel()
	g, _, err := ferc.BuildGraph(exportFixtures(t))
	if err != nil {
		t.Fatalf("BuildGraph error = %v", err)
	}

	chain := g.Resolve("Blue Ridge Solar")
	if chain.UltimateParent != "Meridian Global Holdings Inc." {
		t.Errorf("UltimateParent = %q, want Meridian Global Holdings Inc.", chain.UltimateParent)
	}
	if len(chain.Hops) < 3 {
		t.Errorf("got %d hops, want the full multi-hop chain: %+v", len(chain.Hops), chain.Hops)
	}
	for i, h := range chain.Hops {
		if h.Depth != i+1 {
			t.Errorf("hop %d has depth %d", i, h.Depth)
		}
		if h.SourceDataset == "" || h.Regime == "" {
			t.Errorf("hop %d does not record its evidence: %+v", i, h)
		}
	}
	if chain.CycleDetected || chain.Truncated {
		t.Errorf("unexpected cycle or truncation: %+v", chain)
	}
}

// TestGraph_normalisesEntityNamesAcrossDatasets: the same company is spelled
// three ways across the fixtures, and joining on the raw string loses the chain.
func TestGraph_normalisesEntityNamesAcrossDatasets(t *testing.T) {
	t.Parallel()
	cases := []struct{ a, b string }{
		{"Blue Ridge Renewables, L.L.C.", "BLUE RIDGE RENEWABLES LLC"},
		{"Meridian Global Holdings Inc.", "Meridian Global Holdings, Inc"},
		{"Vanguard Merchant Power LLC", "Vanguard Merchant Power, L.L.C."},
		{"Apex Global Capital LP", "APEX GLOBAL CAPITAL, L.P."},
	}
	for _, tc := range cases {
		if ferc.NormalizeEntity(tc.a) != ferc.NormalizeEntity(tc.b) {
			t.Errorf("NormalizeEntity(%q) = %q != NormalizeEntity(%q) = %q",
				tc.a, ferc.NormalizeEntity(tc.a), tc.b, ferc.NormalizeEntity(tc.b))
		}
	}
	// Different companies must stay different: word order is meaning.
	if ferc.NormalizeEntity("Blue Ridge Solar LLC") == ferc.NormalizeEntity("Solar Blue Ridge LLC") {
		t.Error("NormalizeEntity collapsed two different companies")
	}
	// A holdco must not collapse into its operating twin.
	if ferc.NormalizeEntity("Permian Wind HoldCo LLC") == ferc.NormalizeEntity("Permian Wind LLC") {
		t.Error("NormalizeEntity collapsed a holding company into its operating company")
	}
	if ferc.NormalizeEntity("   ") != "" || ferc.NormalizeEntity("") != "" {
		t.Error("a blank name must normalise to empty")
	}
	// A bare corporate form must not normalise away to nothing.
	if ferc.NormalizeEntity("LLC") == "" {
		t.Error("a single-word name must survive suffix stripping")
	}
}

// TestGraph_edgesRecordTheirSourceDatasetPerHop is the requirement that a
// consumer can tell a weighted Form 556 edge from an unweighted MBR one.
func TestGraph_edgesRecordTheirSourceDatasetPerHop(t *testing.T) {
	t.Parallel()
	g, _, err := ferc.BuildGraph(exportFixtures(t))
	if err != nil {
		t.Fatal(err)
	}
	// Gulf Coast Peaker I is a merchant plant: it files no Form 556, so its
	// only evidence is MBR affiliation, and the chain must say so.
	chain := g.Resolve("Gulf Coast Peaker I LLC")
	if chain.UltimateParent != "Apex Global Capital LP" {
		t.Errorf("UltimateParent = %q, want Apex Global Capital LP", chain.UltimateParent)
	}
	if chain.FullyWeighted {
		t.Error("a chain of MBR edges must not report FullyWeighted")
	}
	if chain.CumulativePercent != nil {
		t.Errorf("CumulativePercent = %v; an unweighted chain has no cumulative share", *chain.CumulativePercent)
	}
	if chain.Confidence != ferc.ConfidenceLow {
		t.Errorf("Confidence = %q, want low for an MBR-only chain", chain.Confidence)
	}
	notes := strings.ToLower(strings.Join(chain.Notes, " | "))
	if !strings.Contains(notes, "affiliation is not a quantified ownership share") {
		t.Errorf("notes do not explain the low confidence: %s", notes)
	}
	for _, h := range chain.Hops {
		if h.Regime != ferc.RegimeMBR {
			t.Errorf("hop regime = %q, want mbr", h.Regime)
		}
		if h.Weighted || h.PercentEquity != nil {
			t.Errorf("MBR hop claims a weight: %+v", h)
		}
		if h.SourceDataset != ferc.SpecMBREntitiesToEntities.Key &&
			h.SourceDataset != ferc.SpecMBREntitiesToGenAssets.Key {
			t.Errorf("hop source dataset = %q", h.SourceDataset)
		}
	}
	if len(chain.Regimes) != 1 || chain.Regimes[0] != ferc.RegimeMBR {
		t.Errorf("Regimes = %v, want [mbr]", chain.Regimes)
	}
}

func TestGraph_fullyWeightedChainReportsACumulativeShare(t *testing.T) {
	t.Parallel()
	pct := func(v float64) *float64 { return &v }
	g := ferc.NewGraph()
	g.AddEdges(
		ferc.OwnershipEdge{
			Owned: "SPV LLC", Owner: "Mid HoldCo LLC",
			OwnedKey: ferc.NormalizeEntity("SPV LLC"), OwnerKey: ferc.NormalizeEntity("Mid HoldCo LLC"),
			Kind: ferc.EdgeDirectOwnership, Regime: ferc.RegimeForm556, Weighted: true,
			SourceDataset: ferc.SpecForm556Direct.Key, PercentEquity: pct(50),
		},
		ferc.OwnershipEdge{
			Owned: "Mid HoldCo LLC", Owner: "Top Parent Inc",
			OwnedKey: ferc.NormalizeEntity("Mid HoldCo LLC"), OwnerKey: ferc.NormalizeEntity("Top Parent Inc"),
			Kind: ferc.EdgeUpstreamOwnership, Regime: ferc.RegimeForm556, Weighted: true,
			SourceDataset: ferc.SpecForm556Upstream.Key, PercentEquity: pct(40), Sequence: 1,
		},
	)
	chain := g.Resolve("SPV LLC")
	if !chain.FullyWeighted {
		t.Fatal("FullyWeighted = false for a chain where every hop has a percentage")
	}
	if chain.CumulativePercent == nil {
		t.Fatal("CumulativePercent is nil")
	}
	if got := *chain.CumulativePercent; got < 19.99 || got > 20.01 {
		t.Errorf("CumulativePercent = %v, want 20 (50%% of 40%%)", got)
	}
	if chain.Confidence != ferc.ConfidenceHigh {
		t.Errorf("Confidence = %q, want high", chain.Confidence)
	}
}

func TestGraph_nullPercentEquityDowngradesConfidenceWithoutInventingAWeight(t *testing.T) {
	t.Parallel()
	// The Form 556 line 5b case: an owner is named but its percentage is null.
	g, _, err := ferc.BuildGraph(exportFixtures(t))
	if err != nil {
		t.Fatal(err)
	}
	chain := g.Resolve("Kent County Peaker")
	if chain.UltimateParent != "Anonymous Sponsor Fund IV LP" {
		t.Errorf("UltimateParent = %q", chain.UltimateParent)
	}
	if chain.FullyWeighted {
		t.Error("a chain containing a null percentage must not be FullyWeighted")
	}
	if chain.CumulativePercent != nil {
		t.Error("a partial product must not be reported as a cumulative share")
	}
	if chain.Confidence == ferc.ConfidenceHigh {
		t.Error("Confidence must be downgraded when a hop has no percentage")
	}
	for _, h := range chain.Hops {
		if h.PercentEquity != nil && *h.PercentEquity == 0 {
			t.Error("a null percentage was materialised as zero")
		}
	}
}

func TestGraph_cyclesAreReportedNotFatal(t *testing.T) {
	t.Parallel()
	// Circular ownership genuinely occurs in these filings.
	g, _, err := ferc.BuildGraph(exportFixtures(t))
	if err != nil {
		t.Fatal(err)
	}
	chain := g.Resolve("Circular One")
	if !chain.CycleDetected {
		t.Fatalf("a reciprocal ownership pair must be reported as a cycle: %+v", chain)
	}
	if chain.Confidence != ferc.ConfidenceLow {
		t.Errorf("Confidence = %q, want low after a cycle", chain.Confidence)
	}
	if !strings.Contains(strings.Join(chain.Notes, " "), "cycle") {
		t.Errorf("notes do not mention the cycle: %v", chain.Notes)
	}
}

func TestGraph_depthIsBounded(t *testing.T) {
	t.Parallel()
	// A long but acyclic chain must terminate at MaxChainDepth rather than
	// running until a Lambda times out.
	g := ferc.NewGraph()
	const n = ferc.MaxChainDepth + 10
	for i := range n {
		owned := "Level " + string(rune('A'+i%26)) + strings.Repeat("x", i)
		owner := "Level " + string(rune('A'+(i+1)%26)) + strings.Repeat("x", i+1)
		g.AddEdge(ferc.OwnershipEdge{
			Owned: owned, Owner: owner,
			OwnedKey: ferc.NormalizeEntity(owned), OwnerKey: ferc.NormalizeEntity(owner),
			Kind: ferc.EdgeUpstreamOwnership, Regime: ferc.RegimeForm556,
			SourceDataset: ferc.SpecForm556Upstream.Key, Weighted: true,
		})
	}
	chain := g.Resolve("Level A")
	if !chain.Truncated {
		t.Errorf("a chain longer than MaxChainDepth must report Truncated, got %d hops", len(chain.Hops))
	}
	if len(chain.Hops) > ferc.MaxChainDepth {
		t.Errorf("walked %d hops, above the MaxChainDepth of %d", len(chain.Hops), ferc.MaxChainDepth)
	}
	if chain.Confidence != ferc.ConfidenceLow {
		t.Errorf("Confidence = %q, want low after truncation", chain.Confidence)
	}
}

func TestGraph_unknownEntityIsNotAnError(t *testing.T) {
	t.Parallel()
	g, _, err := ferc.BuildGraph(exportFixtures(t))
	if err != nil {
		t.Fatal(err)
	}
	chain := g.Resolve("Some Company Nobody Filed About LLC")
	if len(chain.Hops) != 0 {
		t.Errorf("got %d hops for an unknown entity", len(chain.Hops))
	}
	if chain.UltimateParent != "Some Company Nobody Filed About LLC" {
		t.Errorf("UltimateParent = %q, want the entity itself", chain.UltimateParent)
	}
	if chain.Confidence != ferc.ConfidenceNone {
		t.Errorf("Confidence = %q, want none", chain.Confidence)
	}
	// The most common reason to find nothing is that nobody was required to
	// report it, and the caller has to be told that.
	notes := strings.ToLower(strings.Join(chain.Notes, " "))
	if !strings.Contains(notes, "absence of an edge is not evidence") {
		t.Errorf("notes do not warn about coverage: %v", chain.Notes)
	}

	empty := g.Resolve("   ")
	if empty.Confidence != ferc.ConfidenceNone || len(empty.Hops) != 0 {
		t.Errorf("a blank name must resolve to nothing: %+v", empty)
	}
}

func TestGraph_ambiguousOwnershipIsFlagged(t *testing.T) {
	t.Parallel()
	// Permian Wind Farm has two direct owners in the fixture, 60/40.
	g, _, err := ferc.BuildGraph(exportFixtures(t))
	if err != nil {
		t.Fatal(err)
	}
	owners := g.OwnersOf("Permian Wind Farm")
	if len(owners) != 2 {
		t.Fatalf("OwnersOf returned %d owners, want 2", len(owners))
	}
	// Best evidence first: the 60% holder before the 40% one.
	if owners[0].PercentEquity == nil || *owners[0].PercentEquity != 60 {
		t.Errorf("owners are not ordered by evidence: %+v", owners[0])
	}
	chain := g.Resolve("Permian Wind Farm")
	if !chain.Ambiguous {
		t.Error("a facility with two owners must produce an Ambiguous chain")
	}
	if chain.Confidence == ferc.ConfidenceHigh {
		t.Error("an ambiguous chain must not be high confidence")
	}
}

// TestGraph_eiaPlantCodeIsTheCrossDomainJoin: EIA_Plant_Code in dataset 16 is
// what links the corporate graph to physical plant data and onward to EIA-860M.
func TestGraph_eiaPlantCodeIsTheCrossDomainJoin(t *testing.T) {
	t.Parallel()
	g, _, err := ferc.BuildGraph(exportFixtures(t))
	if err != nil {
		t.Fatal(err)
	}
	byPlant := g.PlantOwners()
	// 66342 is the EIA plant code of a real ERCOT generator in the EIA-860M
	// fixture in internal/sources/eia, which is the point of the join.
	edges, ok := byPlant["66342"]
	if !ok || len(edges) == 0 {
		t.Fatalf("plant 66342 is not indexed; PlantOwners has %d entries", len(byPlant))
	}
	for _, e := range edges {
		if e.EIAPlantCode != "66342" {
			t.Errorf("edge indexed under the wrong plant: %+v", e)
		}
		if e.Kind != ferc.EdgeGenerationAsset {
			t.Errorf("edge kind = %q", e.Kind)
		}
	}

	chains := g.ResolvePlant("66342")
	if len(chains) == 0 {
		t.Fatal("ResolvePlant returned nothing")
	}
	if chains[0].UltimateParent != "Apex Global Capital LP" {
		t.Errorf("plant 66342 resolves to %q, want Apex Global Capital LP", chains[0].UltimateParent)
	}
	if g.ResolvePlant("does-not-exist") != nil {
		t.Error("an unknown plant code must resolve to nil")
	}
	// A row with no plant code must not be indexed under the empty string.
	if _, bad := byPlant[""]; bad {
		t.Error("an edge with no EIA plant code was indexed under the empty key")
	}
}

func TestGraph_resolutionIsDeterministic(t *testing.T) {
	t.Parallel()
	// Chain contents reach the content hash of an emitted record, so map
	// iteration order must not leak into them.
	fixtures := exportFixtures(t)
	g, _, err := ferc.BuildGraph(fixtures)
	if err != nil {
		t.Fatal(err)
	}
	first := g.Resolve("Blue Ridge Solar")
	for range 30 {
		g2, _, err := ferc.BuildGraph(fixtures)
		if err != nil {
			t.Fatal(err)
		}
		got := g2.Resolve("Blue Ridge Solar")
		if got.UltimateParent != first.UltimateParent || len(got.Hops) != len(first.Hops) {
			t.Fatalf("resolution is not deterministic:\n%+v\n%+v", first, got)
		}
		for i := range got.Hops {
			a, b := got.Hops[i], first.Hops[i]
			if a.From != b.From || a.To != b.To || a.Regime != b.Regime ||
				a.SourceDataset != b.SourceDataset || a.Kind != b.Kind ||
				a.Weighted != b.Weighted || a.Depth != b.Depth {
				t.Fatalf("hop %d differs: %+v vs %+v", i, a, b)
			}
			// Compare percentages by value; the pointers are necessarily
			// distinct across two independently built graphs.
			switch {
			case (a.PercentEquity == nil) != (b.PercentEquity == nil):
				t.Fatalf("hop %d percent equity presence differs", i)
			case a.PercentEquity != nil && *a.PercentEquity != *b.PercentEquity:
				t.Fatalf("hop %d percent equity = %v vs %v", i, *a.PercentEquity, *b.PercentEquity)
			}
		}
	}
}

func TestParseDataset_droppedRowsBecomeWarningsNotSilentLosses(t *testing.T) {
	t.Parallel()
	// The fixtures contain a Form 556 row with no owner name and an MBR row
	// with no reportable entity. Both must be dropped and both must be visible.
	direct := parse(t, ferc.SpecForm556Direct.Key, "form556_direct_ownership.csv")
	if len(direct.Warnings) == 0 {
		t.Error("a row with no owner was dropped silently")
	}
	for _, e := range direct.Edges {
		if !e.Valid() {
			t.Errorf("an invalid edge reached the output: %+v", e)
		}
	}
	genAssets := parse(t, ferc.SpecMBREntitiesToGenAssets.Key, "mbr_entities_to_gen_assets.csv")
	if len(genAssets.Warnings) == 0 {
		t.Error("the row with no EIA plant code was dropped silently")
	}
	for _, e := range genAssets.Edges {
		if e.EIAPlantCode == "" {
			t.Error("an edge with no plant code reached the output")
		}
	}
}

func TestParseDataset_missingRequiredColumnFailsLoudly(t *testing.T) {
	t.Parallel()
	// Emitting zero edges from a 221,341-row export is the failure that goes
	// unnoticed for a month, so a schema change must be an error.
	body := []byte("Form556_ID,Submission_ID,Facility_Name\n1,2,Blue Ridge Solar\n")
	_, err := ferc.ParseDataset(ferc.SpecForm556Upstream.Key, body)
	if err == nil {
		t.Fatal("a missing required column must be an error")
	}
	for _, want := range []string{"Docket_Number", "Upstream_Owner_Name", "Facility_Name"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error omits %q, so a reader cannot diagnose the drift: %v", want, err)
		}
	}
	if _, err := ferc.ParseDataset("not_a_dataset", body); err == nil {
		t.Error("an unknown dataset key must be an error")
	}
}

func TestParseDataset_cidListingAndFacilityTable(t *testing.T) {
	t.Parallel()
	cid := parse(t, ferc.SpecCIDListing.Key, "cid_listing.csv")
	if len(cid.Companies) != 3 {
		t.Fatalf("got %d companies, want 3", len(cid.Companies))
	}
	for _, c := range cid.Companies {
		if c.CID == "" || c.OrganizationName == "" {
			t.Errorf("incomplete company row: %+v", c)
		}
		// The normalised key is what joins the CID registry to the graph.
		if c.EntityKey != ferc.NormalizeEntity(c.OrganizationName) {
			t.Errorf("EntityKey = %q, want the normalised organisation name", c.EntityKey)
		}
	}

	main := parse(t, ferc.SpecForm556Main.Key, "form556_main.csv")
	if len(main.Facilities) != 2 {
		t.Fatalf("got %d facilities, want 2", len(main.Facilities))
	}
	f := main.Facilities[0]
	if f.DocketNumber != "QF23-1234-000" || f.FacilityName != "Blue Ridge Solar" {
		t.Errorf("facility = %+v", f)
	}
	if f.Latitude == nil || f.Longitude == nil {
		t.Error("Form 556 coordinates were dropped")
	}
	if f.Coverage.Regime != ferc.RegimeForm556 {
		t.Error("facility rows must carry the Form 556 coverage boundary")
	}
	// "None" in a numeric column must become nil, not zero.
	if main.Facilities[1].MaxNetPowerCapacityMW != nil {
		t.Errorf("MaxNetPwr_Capacity 'None' became %v, want nil", *main.Facilities[1].MaxNetPowerCapacityMW)
	}
}

func TestOwnershipEdge_naturalKeyKeepsDistinctFilingsApart(t *testing.T) {
	t.Parallel()
	base := ferc.OwnershipEdge{
		Owned: "SPV", Owner: "Parent", OwnedKey: "spv", OwnerKey: "parent",
		Kind: ferc.EdgeUpstreamOwnership, SourceDataset: ferc.SpecForm556Upstream.Key,
		DocketNumber: "QF23-1234-000", Sequence: 1,
	}
	other := base
	other.DocketNumber = "QF24-5555-000"
	if strings.Join(base.NaturalKey(), "|") == strings.Join(other.NaturalKey(), "|") {
		t.Error("the same pair in two filings must produce distinct records")
	}
	seq2 := base
	seq2.Sequence = 2
	if strings.Join(base.NaturalKey(), "|") == strings.Join(seq2.NaturalKey(), "|") {
		t.Error("two positions in one chain must produce distinct records")
	}
	same := base
	if strings.Join(base.NaturalKey(), "|") != strings.Join(same.NaturalKey(), "|") {
		t.Error("identical edges must produce identical keys")
	}
}

func TestCoverageFor_bothRegimesStateTheirLimits(t *testing.T) {
	t.Parallel()
	f556 := ferc.CoverageFor(ferc.RegimeForm556, "x")
	if !f556.Weighted || len(f556.Limits) == 0 {
		t.Errorf("Form 556 coverage = %+v", f556)
	}
	mbr := ferc.CoverageFor(ferc.RegimeMBR, "x")
	if mbr.Weighted {
		t.Error("MBR coverage must not claim weights")
	}
	limits := strings.ToLower(strings.Join(mbr.Limits, " | "))
	for _, must := range []string{"no ownership percentages", "order 860", "ercot"} {
		if !strings.Contains(limits, must) {
			t.Errorf("MBR limits omit %q: %s", must, limits)
		}
	}
}
