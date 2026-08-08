package ferc

import (
	"sort"
	"strings"
)

// Graph is an in-memory ownership graph assembled from [OwnershipEdge] values
// of either regime.
//
// It is the answer to "who is behind this SPV": given a vehicle name, walk the
// Owner direction until nothing above it is known, and report both the answer
// and how much the answer should be trusted.
//
// A Graph is not safe for concurrent mutation. Build it once, then read it.
type Graph struct {
	// owners maps a normalised entity key to the edges naming its owners.
	owners map[string][]OwnershipEdge
	// display maps a normalised key back to the most common spelling seen, so
	// results are readable rather than normalised mush.
	display map[string]map[string]int
	// edges is every accepted edge, in insertion order.
	edges []OwnershipEdge
}

// NewGraph returns an empty graph.
func NewGraph() *Graph {
	return &Graph{
		owners:  map[string][]OwnershipEdge{},
		display: map[string]map[string]int{},
	}
}

// AddEdge inserts one edge. Edges with a missing endpoint are ignored: an edge
// to the empty string would join every entity to every other.
func (g *Graph) AddEdge(e OwnershipEdge) {
	if !e.Valid() {
		return
	}
	g.owners[e.OwnedKey] = append(g.owners[e.OwnedKey], e)
	g.noteDisplay(e.OwnedKey, e.Owned)
	g.noteDisplay(e.OwnerKey, e.Owner)
	g.edges = append(g.edges, e)
}

// AddEdges inserts many edges.
func (g *Graph) AddEdges(edges ...OwnershipEdge) {
	for _, e := range edges {
		g.AddEdge(e)
	}
}

// Len returns how many edges the graph holds.
func (g *Graph) Len() int { return len(g.edges) }

// Edges returns every edge in insertion order. The slice is a fresh copy.
func (g *Graph) Edges() []OwnershipEdge {
	return append([]OwnershipEdge(nil), g.edges...)
}

// OwnersOf returns the edges naming the owners of an entity, best evidence
// first: weighted Form 556 edges before unweighted MBR ones, then by descending
// equity, then by name so the order is deterministic.
func (g *Graph) OwnersOf(name string) []OwnershipEdge {
	key := NormalizeEntity(name)
	edges := append([]OwnershipEdge(nil), g.owners[key]...)
	sortEdgesByEvidence(edges)
	return edges
}

// DisplayName returns the most frequently seen spelling of a normalised key.
// Ties break alphabetically so the result is deterministic across runs, which
// matters because it reaches the content hash of an emitted chain.
func (g *Graph) DisplayName(key string) string {
	counts := g.display[key]
	if len(counts) == 0 {
		return key
	}
	best, bestN := "", -1
	for name, n := range counts {
		if n > bestN || (n == bestN && name < best) {
			best, bestN = name, n
		}
	}
	return best
}

func (g *Graph) noteDisplay(key, name string) {
	name = strings.TrimSpace(name)
	if key == "" || name == "" {
		return
	}
	if g.display[key] == nil {
		g.display[key] = map[string]int{}
	}
	g.display[key][name]++
}

// Resolve walks from an entity to its ultimate parent.
//
// The walk always takes the best-evidence edge at each step — a weighted
// Form 556 edge in preference to an unweighted MBR affiliation — and records
// every branch point it passed. A cycle or the depth limit stops the walk and
// is reported on the [Chain] rather than raised as an error: circular ownership
// genuinely occurs in these filings, and refusing to answer is less useful than
// answering with the caveat attached.
//
// Resolving an entity the graph has never seen returns a chain whose ultimate
// parent is the entity itself, with [ConfidenceNone]. That is not an error: the
// most common reason to find nothing is that the regime never required anyone
// to report it, which is exactly what [Coverage] exists to say.
func (g *Graph) Resolve(name string) Chain {
	startKey := NormalizeEntity(name)
	chain := Chain{
		Start:          strings.TrimSpace(name),
		StartKey:       startKey,
		UltimateParent: strings.TrimSpace(name),
		Confidence:     ConfidenceNone,
	}
	if startKey == "" {
		chain.Notes = append(chain.Notes, "the supplied name normalised to empty")
		return chain
	}
	// Only adopt a graph spelling when the graph has actually seen the entity;
	// otherwise DisplayName falls back to the normalised key and an unknown
	// entity would be reported as its own lower-cased, suffix-stripped form.
	if _, known := g.display[startKey]; known {
		if display := g.DisplayName(startKey); display != "" {
			chain.UltimateParent = display
		}
	}

	visited := map[string]bool{startKey: true}
	current := startKey
	regimes := map[Regime]bool{}
	allWeighted := true
	cumulative := 1.0

	for depth := 1; ; depth++ {
		candidates := g.owners[current]
		if len(candidates) == 0 {
			break
		}
		if depth > MaxChainDepth {
			chain.Truncated = true
			chain.Notes = append(chain.Notes,
				"walk stopped at the maximum chain depth; the ultimate parent may lie further up")
			break
		}
		sorted := append([]OwnershipEdge(nil), candidates...)
		sortEdgesByEvidence(sorted)
		if len(distinctOwners(sorted)) > 1 {
			chain.Ambiguous = true
		}

		// Prefer an edge that does not immediately close a cycle, so a
		// reciprocal affiliation pair does not stop a walk that could continue.
		next := sorted[0]
		for _, e := range sorted {
			if !visited[e.OwnerKey] {
				next = e
				break
			}
		}
		if visited[next.OwnerKey] {
			chain.CycleDetected = true
			chain.Notes = append(chain.Notes,
				"walk stopped on a cycle: "+g.DisplayName(next.OwnerKey)+" was already visited")
			break
		}

		hop := ChainHop{
			From:          g.DisplayName(current),
			To:            g.DisplayName(next.OwnerKey),
			Regime:        next.Regime,
			SourceDataset: next.SourceDataset,
			Kind:          next.Kind,
			PercentEquity: next.PercentEquity,
			Weighted:      next.Weighted,
			Depth:         depth,
		}
		chain.Hops = append(chain.Hops, hop)
		regimes[next.Regime] = true
		if next.PercentEquity == nil {
			allWeighted = false
		} else {
			cumulative *= *next.PercentEquity / 100
		}

		visited[next.OwnerKey] = true
		current = next.OwnerKey
		chain.UltimateParent = hop.To
	}

	for r := range regimes {
		chain.Regimes = append(chain.Regimes, r)
	}
	sort.Slice(chain.Regimes, func(i, j int) bool { return chain.Regimes[i] < chain.Regimes[j] })

	chain.FullyWeighted = len(chain.Hops) > 0 && allWeighted
	if chain.FullyWeighted {
		pct := cumulative * 100
		chain.CumulativePercent = &pct
	}
	chain.Confidence, chain.Notes = grade(chain, regimes)
	return chain
}

// grade assigns a confidence and explains it.
func grade(c Chain, regimes map[Regime]bool) (Confidence, []string) {
	notes := c.Notes
	switch {
	case len(c.Hops) == 0:
		return ConfidenceNone, append(notes,
			"no owner is recorded for this entity in either regime; absence of an edge is not evidence of independence")
	case c.CycleDetected || c.Truncated:
		return ConfidenceLow, notes
	}

	onlyMBR := regimes[RegimeMBR] && !regimes[RegimeForm556]
	mixed := regimes[RegimeMBR] && regimes[RegimeForm556]

	switch {
	case onlyMBR:
		return ConfidenceLow, append(notes,
			"every hop is an unweighted MBR affiliation edge; affiliation is not a quantified ownership share")
	case mixed:
		return ConfidenceMedium, append(notes,
			"the chain mixes weighted Form 556 edges with unweighted MBR affiliation edges")
	case c.Ambiguous:
		return ConfidenceMedium, append(notes,
			"at least one entity has more than one recorded owner; this is one path, not the only path")
	case c.FullyWeighted:
		return ConfidenceHigh, append(notes,
			"every hop is a Form 556 edge carrying an equity percentage")
	default:
		return ConfidenceMedium, append(notes,
			"the chain is entirely Form 556 but at least one hop has a null Percent_Equity, "+
				"which is common for owners reported under the line 5b threshold")
	}
}

// sortEdgesByEvidence orders edges best-evidence-first, deterministically.
func sortEdgesByEvidence(edges []OwnershipEdge) {
	sort.SliceStable(edges, func(i, j int) bool {
		a, b := edges[i], edges[j]
		// A weighted edge beats an unweighted one.
		if aw, bw := a.PercentEquity != nil, b.PercentEquity != nil; aw != bw {
			return aw
		}
		// Form 556 beats MBR.
		if a.Regime != b.Regime {
			return a.Regime == RegimeForm556
		}
		// A nearer upstream hop beats a further one.
		if a.Sequence != b.Sequence {
			return a.Sequence < b.Sequence
		}
		// Larger equity beats smaller.
		if a.PercentEquity != nil && b.PercentEquity != nil && *a.PercentEquity != *b.PercentEquity {
			return *a.PercentEquity > *b.PercentEquity
		}
		if a.OwnerKey != b.OwnerKey {
			return a.OwnerKey < b.OwnerKey
		}
		return a.SourceDataset < b.SourceDataset
	})
}

// distinctOwners returns the distinct owner keys among edges.
func distinctOwners(edges []OwnershipEdge) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range edges {
		if !seen[e.OwnerKey] {
			seen[e.OwnerKey] = true
			out = append(out, e.OwnerKey)
		}
	}
	return out
}

// ChainFromUpstreamSequence assembles the multi-hop chain a single Form 556
// filing declares, ordered by Sequence.
//
// This is the raw shape of Form 556 upstream ownership: one filing lists its
// whole chain as a flat set of rows with a Sequence column, and the chain is
// recovered by sorting on it. It is exposed separately from [Graph.Resolve]
// because a single filing's declared chain is a stronger claim than a path
// stitched together across filings, and a consumer may want only the former.
//
// Rows with a duplicate Sequence are kept in input order, so a filing that
// repeats a position does not lose a hop.
func ChainFromUpstreamSequence(edges []OwnershipEdge) []OwnershipEdge {
	out := make([]OwnershipEdge, 0, len(edges))
	for _, e := range edges {
		if e.Kind == EdgeUpstreamOwnership && e.Valid() {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].DocketNumber != out[j].DocketNumber {
			return out[i].DocketNumber < out[j].DocketNumber
		}
		return out[i].Sequence < out[j].Sequence
	})
	return out
}

// PlantOwners indexes the graph by EIA plant code.
//
// EIA_Plant_Code in the MBR entities-to-generation-assets dataset is the join
// between this corporate graph and physical plant data, so this is the entry
// point for "who owns the entity that operates plant 66342".
func (g *Graph) PlantOwners() map[string][]OwnershipEdge {
	out := map[string][]OwnershipEdge{}
	for _, e := range g.edges {
		if e.EIAPlantCode != "" {
			out[e.EIAPlantCode] = append(out[e.EIAPlantCode], e)
		}
	}
	for _, edges := range out {
		sortEdgesByEvidence(edges)
	}
	return out
}

// ResolvePlant walks from every entity linked to an EIA plant code to its
// ultimate parent, best evidence first. It returns nil when the plant code is
// unknown to the graph.
func (g *Graph) ResolvePlant(eiaPlantCode string) []Chain {
	edges := g.PlantOwners()[strings.TrimSpace(eiaPlantCode)]
	if len(edges) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []Chain
	for _, e := range edges {
		if seen[e.OwnerKey] {
			continue
		}
		seen[e.OwnerKey] = true
		out = append(out, g.Resolve(e.Owner))
	}
	return out
}
