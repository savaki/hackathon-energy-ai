package txcomptroller

import (
	"sort"
	"strings"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// ProjectType is a coarse classification of what a filing is probably about.
//
// It is a hint, never a fact. The strongest evidence available here is the
// statutory scope of the programme the filing was made under, which constrains
// what a project can be without identifying it.
type ProjectType string

const (
	// ProjectTypeUnknown means no evidence pointed either way.
	ProjectTypeUnknown ProjectType = "unknown"
	// ProjectTypeDataCenter is a data centre or comparable large computing load.
	ProjectTypeDataCenter ProjectType = "data_center"
	// ProjectTypeGeneration is electricity generation or storage.
	ProjectTypeGeneration ProjectType = "generation"
	// ProjectTypeManufacturing is advanced manufacturing or industrial plant.
	ProjectTypeManufacturing ProjectType = "manufacturing"
	// ProjectTypeOther is a project that is clearly none of the above —
	// retail, housing, hotels — and can be filtered out cheaply.
	ProjectTypeOther ProjectType = "other"
)

// Confidence grades how much weight a hint deserves.
type Confidence string

const (
	// ConfidenceNone is the absence of evidence.
	ConfidenceNone Confidence = "none"
	// ConfidenceLow is a single weak keyword match.
	ConfidenceLow Confidence = "low"
	// ConfidenceMedium is a name or scope match with no contradicting evidence.
	ConfidenceMedium Confidence = "medium"
	// ConfidenceHigh is a statutory constraint, or agreeing name and scope
	// evidence. A statutory exclusion is the only evidence in this source that
	// constrains rather than suggests.
	ConfidenceHigh Confidence = "high"
)

// ProjectTypeHint is the derived classification carried on every record.
//
// Reasons are always populated when Type is not [ProjectTypeUnknown], because a
// classification a human cannot audit is not usable as evidence — the product
// claim is "here is the filing that justifies this".
type ProjectTypeHint struct {
	// Type is the most likely project type.
	Type ProjectType `json:"type"`
	// Confidence grades the evidence.
	Confidence Confidence `json:"confidence"`
	// Reasons are the human-readable findings that produced Type, in the order
	// they were applied.
	Reasons []string `json:"reasons,omitempty"`
	// Excluded lists types the filing venue rules out by statute. This is the
	// high-value field: JETI cannot fund a data centre, so a JETI filing
	// excludes one no matter what the project name says.
	Excluded []ProjectType `json:"excluded,omitempty"`
	// Venue is the table the evidence came from.
	Venue TableName `json:"venue"`
}

// keyword sets, lower case. These are matched against the concatenation of the
// project or entity name and any scope or summary text.
var (
	dataCenterKeywords = []string{
		"data center", "data centre", "datacenter", "datacentre",
		" dc ", " dc rz", "hyperscale", "colocation", "co-location",
		"server farm", "cloud campus", "compute campus", "digital infrastructure",
	}
	generationKeywords = []string{
		"solar", "wind", "battery", "bess", "energy storage", "generating",
		"generation", "power plant", "powerplant", "peaker", "combined cycle",
		"turbine", "photovoltaic", "geothermal", "nuclear", "cogeneration",
		"electric generation", "megawatt", " mw ",
	}
	manufacturingKeywords = []string{
		"manufacturing", "fabrication", "fab ", "semiconductor", "refinery",
		"petrochemical", "chemical plant", "steel", "cement", "assembly plant",
		"industrial park", "processing facility",
	}
	otherKeywords = []string{
		"retail", "restaurant", "hotel", "grocery", "apartment", "residential",
		"housing", "shopping", "storefront", "mixed-use", "mixed use",
		"downtown revitalization", "sports complex",
	}
)

// DeriveProjectTypeHint classifies a filing from its venue and its free text.
//
// Venue is the load-bearing input. JETI excludes data centres by statute, so a
// JETI filing is high-confidence evidence against one regardless of its name;
// the Chapter 312 and 380 programmes have no such carve-out, so a filing there
// is compatible with a data centre and the name has to do the work.
//
// name is the project, zone or entity name. text is any additional free text —
// the scope and summary fields on Chapter 380, the property-owner name on
// Chapter 312. Either may be empty.
func DeriveProjectTypeHint(venue TableName, name, text string) ProjectTypeHint {
	tbl, known := Lookup(venue)
	hint := ProjectTypeHint{Type: ProjectTypeUnknown, Confidence: ConfidenceNone, Venue: venue}

	haystack := " " + strings.ToLower(field.Norm(name+" "+text)) + " "

	// 1. Statutory exclusions from the filing venue. This is the only evidence
	//    here that constrains rather than suggests, so it is applied first and
	//    can never be overridden by a keyword.
	if known && tbl.ExcludesDataCenters {
		hint.Excluded = append(hint.Excluded, ProjectTypeDataCenter)
		hint.Reasons = append(hint.Reasons,
			"filed under "+string(venue)+", which statutorily excludes data centers")
	}

	// 2. Keyword evidence, strongest category first.
	dc := matches(haystack, dataCenterKeywords)
	gen := matches(haystack, generationKeywords)
	mfg := matches(haystack, manufacturingKeywords)
	oth := matches(haystack, otherKeywords)

	switch {
	case len(dc) > 0 && !slicesContains(hint.Excluded, ProjectTypeDataCenter):
		hint.Type = ProjectTypeDataCenter
		hint.Confidence = confidenceFor(len(dc))
		hint.Reasons = append(hint.Reasons, "name or scope matched "+quoteAll(dc))
	case len(dc) > 0:
		// Named like a data centre but filed somewhere that cannot fund one.
		// Report the contradiction rather than picking a side: it is exactly
		// the case a human should look at.
		hint.Type = ProjectTypeUnknown
		hint.Confidence = ConfidenceLow
		hint.Reasons = append(hint.Reasons,
			"name or scope matched "+quoteAll(dc)+" but the venue excludes data centers; contradictory evidence")
	case len(gen) > 0:
		hint.Type = ProjectTypeGeneration
		hint.Confidence = confidenceFor(len(gen))
		hint.Reasons = append(hint.Reasons, "name or scope matched "+quoteAll(gen))
	case len(mfg) > 0:
		hint.Type = ProjectTypeManufacturing
		hint.Confidence = confidenceFor(len(mfg))
		hint.Reasons = append(hint.Reasons, "name or scope matched "+quoteAll(mfg))
	case len(oth) > 0:
		hint.Type = ProjectTypeOther
		hint.Confidence = confidenceFor(len(oth))
		hint.Reasons = append(hint.Reasons, "name or scope matched "+quoteAll(oth))
	}

	// 3. Venue raises confidence for generation and manufacturing under JETI,
	//    whose statutory scope is exactly those categories.
	if known && tbl.ExcludesDataCenters &&
		(hint.Type == ProjectTypeGeneration || hint.Type == ProjectTypeManufacturing) {
		hint.Confidence = ConfidenceHigh
		hint.Reasons = append(hint.Reasons,
			"JETI's statutory scope is dispatchable generation, advanced manufacturing and critical infrastructure")
	}

	// A venue exclusion is itself high-confidence information even when nothing
	// else matched, so surface it rather than reporting "none".
	if hint.Confidence == ConfidenceNone && len(hint.Excluded) > 0 {
		hint.Confidence = ConfidenceHigh
	}
	return hint
}

// confidenceFor grades a keyword hit count. One weak match is low; two or more
// independent matches is medium. High is reserved for statutory evidence.
func confidenceFor(n int) Confidence {
	if n >= 2 {
		return ConfidenceMedium
	}
	return ConfidenceLow
}

// matches returns the keywords present in haystack, sorted so that the reason
// string is deterministic and a record's content hash is stable across runs.
//
// Overlapping keywords are collapsed to the longest: " dc " and " dc rz" both
// fire on "Kent County DC RZ 2026", but they are one piece of evidence, not
// two, and counting them twice would promote a single weak name match to medium
// confidence. Only independent matches raise confidence.
func matches(haystack string, keywords []string) []string {
	var hits []string
	for _, k := range keywords {
		if strings.Contains(haystack, k) {
			hits = append(hits, k)
		}
	}
	// Longest first, so a shorter keyword contained in an already-accepted one
	// is dropped as redundant.
	sort.Slice(hits, func(i, j int) bool { return len(hits[i]) > len(hits[j]) })
	var kept []string
	for _, h := range hits {
		redundant := false
		for _, k := range kept {
			if strings.Contains(k, strings.TrimSpace(h)) {
				redundant = true
				break
			}
		}
		if !redundant {
			kept = append(kept, h)
		}
	}
	out := make([]string, 0, len(kept))
	for _, k := range kept {
		out = append(out, strings.TrimSpace(k))
	}
	sort.Strings(out)
	return out
}

func quoteAll(ss []string) string {
	q := make([]string, 0, len(ss))
	for _, s := range ss {
		q = append(q, `"`+s+`"`)
	}
	return strings.Join(q, ", ")
}

func slicesContains(hay []ProjectType, needle ProjectType) bool {
	for _, h := range hay {
		if h == needle {
			return true
		}
	}
	return false
}
