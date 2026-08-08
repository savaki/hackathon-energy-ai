// Package ferc crawls FERC's corporate-ownership datasets and eLibrary.
//
// This is the package that answers "who is actually behind this project".
// An interconnection request or a reinvestment zone names a single-purpose
// vehicle — "Kent County DC RZ 2026", "Blue Ridge Solar LLC" — and that name is
// worth little on its own. FERC is the only free, structured, national source
// that maps such a vehicle to the entity that controls it.
//
// # Two ownership regimes, and the gap between them
//
// [RegimeForm556] covers qualifying facilities under PURPA and publishes
// ownership WITH equity percentages, including a multi-hop upstream chain
// ordered by Sequence. [RegimeMBR] covers market-based rate sellers — the
// merchant plants that are not qualifying facilities — and publishes ownership
// edges with NO percentages at all. Both are needed and neither is complete:
//
//   - A merchant gas plant selling at market-based rates files no Form 556, so
//     it is invisible to the weighted graph.
//   - Form 556 line 5b only requires an upstream owner that is BOTH at least
//     10% equity AND an electric utility or holding company, so financial
//     sponsors — the private-equity owner behind most of these vehicles — are
//     systematically under-reported and Percent_Equity is frequently null.
//   - MBR has no percentages whatsoever, verified against the Order 860
//     dictionary. An edge is an edge.
//
// Every [OwnershipEdge] therefore records the regime it came from, the exact
// dataset within that regime, and that regime's known limits. A consumer can
// tell a weighted Form 556 edge from an unweighted MBR one without consulting
// documentation, and [OwnershipEdge.Weighted] is the field to branch on.
// Weights are never invented: an MBR edge's PercentEquity is nil, not zero and
// not an even split.
//
// # The cross-domain join
//
// EIA_Plant_Code in the MBR Entities-to-Generation-Assets dataset is the key
// that links the corporate graph to physical plant data, and onward to EIA-860M
// coordinates. It is carried on the edge as [OwnershipEdge.EIAPlantCode].
//
// # Resolving an SPV to its ultimate parent
//
// [Graph] accumulates edges from both regimes and walks them:
//
//	g := ferc.NewGraph()
//	g.AddEdges(edges...)
//	chain, err := g.Resolve("Blue Ridge Solar LLC")
//	fmt.Println(chain.UltimateParent, chain.Confidence)
//
// The walk is cycle-safe, depth-bounded, and reports which regimes contributed
// which hops, because a chain assembled entirely from unweighted MBR edges
// deserves less trust than one backed by Form 556 percentages.
//
// # Dataset identifiers are resolved at runtime, never hardcoded
//
// FERC warns that dataset IDs may change. [Catalog] resolves them by name from
// the live data catalog and [ErrDatasetNotFound] is raised loudly if one
// disappears, rather than silently crawling whatever now sits at ID 37.
//
// # Access, as of 2026-08-05
//
// The bulk data API at api.data.ferc.gov now requires a free API key; see
// [Config.APIKey] and [ErrAPIKeyRequired]. The data catalog itself, and
// eLibrary, remain open. See NOTES-federal.md for the full discrepancy list.
package ferc
