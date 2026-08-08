package ferc

import (
	"fmt"
	"strings"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// Regime identifies which FERC reporting programme an ownership edge came from.
// It is a first-class field on every edge because the two regimes have
// materially different coverage and precision, and a consumer that treats them
// alike will draw wrong conclusions.
type Regime string

const (
	// RegimeForm556 is Form 556, filed by qualifying facilities under PURPA.
	// Edges carry equity percentages, subject to the line 5b reporting
	// threshold described in [Coverage].
	RegimeForm556 Regime = "form556"
	// RegimeMBR is the market-based rate database, filed by merchant sellers.
	// Edges carry NO percentages at all.
	RegimeMBR Regime = "mbr"
)

// EdgeKind distinguishes the relationships an edge can express.
type EdgeKind string

const (
	// EdgeDirectOwnership is an owner holding equity directly in a facility.
	EdgeDirectOwnership EdgeKind = "direct_ownership"
	// EdgeUpstreamOwnership is a hop in the multi-level chain above a direct
	// owner, ordered by Sequence.
	EdgeUpstreamOwnership EdgeKind = "upstream_ownership"
	// EdgeAffiliation is an MBR entity-to-entity relationship. It asserts an
	// affiliation, not a quantified ownership share.
	EdgeAffiliation EdgeKind = "affiliation"
	// EdgeGenerationAsset links an entity to a physical generating asset and
	// carries the EIA plant code.
	EdgeGenerationAsset EdgeKind = "generation_asset"
)

// MaxChainDepth bounds an ownership walk. Form 556 chains average about 4.7
// hops; anything beyond this is a data error or a cycle, and an unbounded walk
// in a Lambda is a timeout.
const MaxChainDepth = 32

// Coverage states the reporting limits of the regime an edge came from.
//
// It is embedded in every emitted edge rather than documented, because the
// limits are not recoverable from the values. An empty result from this graph
// can mean "no owner" or "an owner nobody was required to report", and only the
// regime's own rules distinguish them.
type Coverage struct {
	// Regime is the reporting programme.
	Regime Regime `json:"regime"`
	// Dataset is the specific table within it.
	Dataset string `json:"dataset"`
	// Weighted reports whether this regime publishes equity percentages at all.
	Weighted bool `json:"weighted"`
	// ReportingThreshold describes who must be reported, in the regime's own
	// terms.
	ReportingThreshold string `json:"reporting_threshold,omitempty"`
	// Limits are the coverage caveats.
	Limits []string `json:"limits"`
}

// form556Coverage is the Form 556 coverage note. The threshold is the important
// part: line 5b requires an upstream owner only when it is BOTH at least 10%
// equity AND an electric utility or holding company, which excludes exactly the
// financial sponsors a user most wants to see.
func form556Coverage(dataset string) Coverage {
	return Coverage{
		Regime:   RegimeForm556,
		Dataset:  dataset,
		Weighted: true,
		ReportingThreshold: "line 5b requires an upstream owner only if it holds at least 10% equity " +
			"AND is an electric utility or a holding company",
		Limits: []string{
			"Covers ONLY qualifying facilities under PURPA. A merchant plant selling at market-based rates files no Form 556 and is absent entirely.",
			"Financial sponsors are systematically under-reported: a private-equity owner that is neither a utility nor a holding company need not be listed.",
			"Percent_Equity is frequently null even for a reported owner.",
			"Ownership is as of the filing date and is not revised when the facility is sold, unless a new certification is filed.",
		},
	}
}

// mbrCoverage is the MBR coverage note. The load-bearing statement is that
// there are no percentages: verified against the Order 860 dictionary, the MBR
// datasets publish edges only.
func mbrCoverage(dataset string) Coverage {
	return Coverage{
		Regime:             RegimeMBR,
		Dataset:            dataset,
		Weighted:           false,
		ReportingThreshold: "affiliation as defined by the market-based rate rules; no equity threshold is published",
		Limits: []string{
			"MBR publishes NO ownership percentages. Edges only, verified against the Order 860 data dictionary.",
			"An MBR edge asserts affiliation or control, which is not the same as an equity share; do not infer a weight from it.",
			"Covers only sellers authorised to sell at market-based rates; a qualifying facility that sells under PURPA may not appear.",
			"Whether sellers operating only inside ERCOT appear at all is unresolved, and it determines Texas coverage. Treat an absence as unknown, not as evidence.",
		},
	}
}

// CoverageFor returns the coverage note for a regime and dataset.
func CoverageFor(regime Regime, dataset string) Coverage {
	if regime == RegimeForm556 {
		return form556Coverage(dataset)
	}
	return mbrCoverage(dataset)
}

// OwnershipEdge is one asserted ownership or affiliation relationship.
//
// The direction is Owner -> Owned: Owner holds, controls or is affiliated with
// Owned. A chain to an ultimate parent is a walk in the Owner direction.
type OwnershipEdge struct {
	// Owned is the entity being owned — the subsidiary, the facility, the SPV.
	Owned string `json:"owned"`
	// Owner is the entity that owns, controls or is affiliated with Owned.
	Owner string `json:"owner"`
	// OwnedKey and OwnerKey are the normalised forms used for graph joins.
	// Entity names are free text and arrive with inconsistent punctuation and
	// suffixes; joining on the raw string loses most of the graph.
	OwnedKey string `json:"owned_key"`
	OwnerKey string `json:"owner_key"`

	// Kind is the relationship type.
	Kind EdgeKind `json:"kind"`
	// Regime is the reporting programme. Branch on this, or on Weighted.
	Regime Regime `json:"regime"`
	// SourceDataset is the specific FERC table this edge came from, by this
	// package's stable key (see [DatasetSpec.Key]).
	SourceDataset string `json:"source_dataset"`

	// PercentEquity is the equity share, 0 to 100, or nil when the regime does
	// not publish one or the filer left it blank.
	//
	// It is a pointer for a reason that matters: an MBR edge has no weight, and
	// encoding that as 0 would make a consumer's sum-to-100 check pass with an
	// entirely fabricated distribution. nil means "not published"; 0 means
	// "published as zero".
	PercentEquity *float64 `json:"percent_equity,omitempty"`
	// Weighted reports whether PercentEquity could ever be populated for this
	// edge's regime. It distinguishes "this regime has no weights" from "this
	// filer left the field blank", which the pointer alone cannot.
	Weighted bool `json:"weighted"`

	// Sequence is the position of an upstream hop within one filing's chain.
	// Ordering by it reconstructs the multi-level chain.
	Sequence int `json:"sequence,omitempty"`

	// DocketNumber is the Form 556 docket, the join key across the three
	// Form 556 tables.
	DocketNumber string `json:"docket_number,omitempty"`
	// FacilityName is the facility a Form 556 edge belongs to.
	FacilityName string `json:"facility_name,omitempty"`
	// IsUtility is Form 556's own flag for whether a direct owner is an
	// electric utility, which is half of the line 5b reporting test.
	IsUtility *bool `json:"is_utility,omitempty"`

	// CID is the FERC company identifier, where the source publishes one.
	CID string `json:"cid,omitempty"`
	// EIAPlantCode is the cross-domain join key from the MBR
	// entities-to-generation-assets table. It is what links this corporate
	// graph to EIA-860M plant records and their coordinates.
	EIAPlantCode string `json:"eia_plant_code,omitempty"`
	// EIAGeneratorID and EIAUnitCode narrow the plant to a unit.
	EIAGeneratorID string `json:"eia_generator_id,omitempty"`
	EIAUnitCode    string `json:"eia_unit_code,omitempty"`
	// RelationshipType is MBR's own label for the relationship.
	RelationshipType string `json:"relationship_type,omitempty"`
	// RelationshipStart and RelationshipEnd bound an MBR relationship in time.
	// An edge with a past end date is history, not current ownership.
	RelationshipStart string `json:"relationship_start,omitempty"`
	RelationshipEnd   string `json:"relationship_end,omitempty"`

	// Coverage carries the regime's limits into the record.
	Coverage Coverage `json:"coverage"`

	// SourceRow is the 1-based row in the source export.
	SourceRow int `json:"source_row,omitempty"`
}

// NaturalKey returns the parts that identify this edge for upsert.
//
// The docket and sequence are included so that the same pair of names appearing
// in two filings, or at two positions in one chain, remain distinct records —
// collapsing them would silently discard the chain's shape.
func (e OwnershipEdge) NaturalKey() []string {
	return []string{
		e.SourceDataset,
		e.DocketNumber,
		e.OwnerKey,
		e.OwnedKey,
		string(e.Kind),
		fmt.Sprint(e.Sequence),
		e.EIAPlantCode,
		e.EIAGeneratorID,
	}
}

// Valid reports whether the edge has both endpoints. A half-populated edge is
// dropped rather than emitted: an edge to "" joins to everything.
func (e OwnershipEdge) Valid() bool { return e.OwnerKey != "" && e.OwnedKey != "" }

// NormalizeEntity reduces a company name to a join key.
//
// FERC entity names are free text and the same company appears as
// "Blue Ridge Solar, LLC", "BLUE RIDGE SOLAR LLC" and "Blue Ridge Solar L.L.C."
// within one dataset. Case, punctuation and the corporate-form suffix are
// removed; word order and everything else is preserved, because "Solar Blue
// Ridge" is a different company.
//
// The suffix is dropped rather than canonicalised because a suffix change on
// re-incorporation is common and is not a change of entity, whereas two
// genuinely different companies almost never differ only by suffix.
func NormalizeEntity(name string) string {
	s := strings.ToLower(field.Norm(name))
	if s == "" {
		return ""
	}
	// Strip punctuation, keeping word boundaries.
	//
	// A period is dropped rather than turned into a space, so "L.L.C." and
	// "L.P." collapse to "llc" and "lp" and match their undotted spellings.
	// Turning it into a separator instead would split "L.P." into "l" and "p",
	// and the suffix stripper would then leave a stray "p" welded to the name.
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '.', r == '\'':
			// dropped, joining the fragments either side
		case r == ' ', r == '-', r == '/', r == '&', r == ',':
			b.WriteByte(' ')
		}
	}
	words := strings.Fields(b.String())
	// Drop trailing corporate-form words, which may stack ("Holdings LLC" keeps
	// "holdings" because it distinguishes a holdco from its operating twin).
	for len(words) > 1 {
		last := words[len(words)-1]
		if !corporateSuffixes[last] {
			break
		}
		words = words[:len(words)-1]
	}
	return strings.Join(words, " ")
}

// corporateSuffixes are trailing words that denote corporate form rather than
// identity. "l l c" appears after punctuation stripping of "L.L.C.".
var corporateSuffixes = map[string]bool{
	"llc": true, "inc": true, "incorporated": true,
	"corp": true, "corporation": true, "co": true, "company": true,
	"lp": true, "llp": true, "lllp": true, "ltd": true, "limited": true,
	"plc": true, "gmbh": true, "sa": true, "nv": true, "bv": true, "ag": true,
	"pllc": true, "pc": true, "trust": true, "partnership": true,
}

// ChainHop is one step of a resolved ownership chain.
type ChainHop struct {
	// From and To are the display names of the two ends of the hop.
	From string `json:"from"`
	To   string `json:"to"`
	// Regime and SourceDataset record where the hop's evidence came from.
	Regime        Regime `json:"regime"`
	SourceDataset string `json:"source_dataset"`
	// Kind is the relationship type.
	Kind EdgeKind `json:"kind"`
	// PercentEquity is the hop's weight, or nil when unpublished.
	PercentEquity *float64 `json:"percent_equity,omitempty"`
	// Weighted reports whether the hop's regime publishes weights at all.
	Weighted bool `json:"weighted"`
	// Depth is the 1-based distance from the entity the walk started at.
	Depth int `json:"depth"`
}

// Chain is a resolved path from an entity to its ultimate parent.
type Chain struct {
	// Start is the entity the walk began at, as supplied.
	Start string `json:"start"`
	// StartKey is its normalised form.
	StartKey string `json:"start_key"`
	// UltimateParent is the display name of the furthest owner reachable.
	// It equals Start when no owner is known.
	UltimateParent string `json:"ultimate_parent"`
	// Hops are the steps taken, nearest first.
	Hops []ChainHop `json:"hops,omitempty"`
	// Regimes are the distinct regimes that contributed evidence, sorted.
	Regimes []Regime `json:"regimes,omitempty"`
	// FullyWeighted is true when every hop carries an equity percentage, and is
	// the only condition under which a cumulative ownership share is meaningful.
	FullyWeighted bool `json:"fully_weighted"`
	// CumulativePercent is the product of the hop percentages, or nil when any
	// hop is unweighted. It is nil rather than a partial product because a
	// partial product silently understates a chain.
	CumulativePercent *float64 `json:"cumulative_percent,omitempty"`
	// Truncated reports that the walk stopped at [MaxChainDepth].
	Truncated bool `json:"truncated"`
	// CycleDetected reports that the walk stopped because it revisited an
	// entity. Circular ownership is real in these filings and is not an error;
	// it is reported so a consumer does not treat the stopping point as a true
	// ultimate parent.
	CycleDetected bool `json:"cycle_detected"`
	// Ambiguous reports that at least one entity had more than one owner, so
	// the chain is one path among several rather than the path.
	Ambiguous bool `json:"ambiguous"`
	// Confidence summarises how much the chain deserves to be trusted.
	Confidence Confidence `json:"confidence"`
	// Notes explain the confidence grade in human terms.
	Notes []string `json:"notes,omitempty"`
}

// Confidence grades a resolved chain.
type Confidence string

const (
	// ConfidenceNone means no owner was found at all.
	ConfidenceNone Confidence = "none"
	// ConfidenceLow means the chain rests on unweighted MBR affiliation edges,
	// or was cut short by a cycle or the depth limit.
	ConfidenceLow Confidence = "low"
	// ConfidenceMedium means the chain is complete but mixes regimes, or has
	// branch points where an entity had several owners.
	ConfidenceMedium Confidence = "medium"
	// ConfidenceHigh means every hop is a weighted Form 556 edge and the walk
	// terminated naturally at an entity with no further owner.
	ConfidenceHigh Confidence = "high"
)
