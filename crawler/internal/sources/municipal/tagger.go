package municipal

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// Energy-relevance tag names. Tags are a closed vocabulary so that a
// downstream ranker can switch on them; the free-text evidence that produced a
// tag travels alongside it in [EnergyRelevance.Matched].
const (
	TagDataCenter       = "data_center"
	TagSubstation       = "substation"
	TagGenerator        = "generator"
	TagBatteryStorage   = "battery_storage"
	TagSwitchgear       = "switchgear"
	TagTransformer      = "transformer"
	TagChillerPlant     = "chiller_plant"
	TagHighPower        = "high_power"
	TagLargeElecService = "large_electrical_service"
)

// Quantity thresholds for the regex-derived tags. A "200 amp" service is a
// house; a "2000 amp" service is a building with a serious load. The MW and
// kVA floors are deliberately low — one megawatt of anything in a municipal
// permit description is worth a human's glance.
const (
	// MinHighPowerMW is the megawatt floor for [TagHighPower].
	MinHighPowerMW = 1.0
	// MinHighPowerKVA is the kVA floor for [TagHighPower].
	MinHighPowerKVA = 1000.0
	// MinLargeServiceAmps is the ampacity floor for [TagLargeElecService].
	MinLargeServiceAmps = 1000.0
)

// EnergyRelevance is the derived tag block carried on every emitted permit.
//
// It is a hint, never an assertion: keyword matching over municipal free text
// cannot see negation, so "No backup batteries or generator proposed"
// (observed live in a fiber-hut description) still tags "generator". That is
// the correct behaviour for a ranking signal — a permit that mentions
// generators at all is worth more attention than one that does not — and the
// Matched list is what lets a human audit the reasoning.
type EnergyRelevance struct {
	// Tags are the canonical tags that fired, sorted. Empty means nothing in
	// the permit's text or quantities looked energy-relevant.
	Tags []string `json:"tags,omitempty"`
	// Matched is the evidence: the keywords and quantity phrases that
	// produced Tags, sorted and de-duplicated so the payload's content hash
	// is stable across runs.
	Matched []string `json:"matched,omitempty"`
}

// Relevant reports whether any tag fired.
func (r EnergyRelevance) Relevant() bool { return len(r.Tags) > 0 }

// energyKeywords maps each canonical tag to the lower-case phrases that imply
// it. Matched against a space-padded lower-cased haystack.
var energyKeywords = map[string][]string{
	TagDataCenter: {
		"data center", "data centre", "datacenter", "datacentre",
		"colocation", "co-location", "hyperscale", "server hall",
		"server farm", "cloud campus", "compute campus",
	},
	TagSubstation:     {"substation", "switchyard"},
	TagGenerator:      {"generator", "genset", "standby power", "backup power"},
	TagBatteryStorage: {"battery", "batteries", "bess", "energy storage"},
	TagSwitchgear:     {"switchgear", "switch gear"},
	TagTransformer:    {"transformer"},
	TagChillerPlant:   {"chiller", "cooling plant", "central utility plant"},
}

// quantityRe finds "<number> <unit>" phrases: megawatts, kVA and ampacity.
// The haystack is already lower case. kV alone is deliberately not matched:
// "12 kv" appears in ordinary utility notes far too often to be a signal.
var quantityRe = regexp.MustCompile(`(\d[\d,]*(?:\.\d+)?)\s*(megawatts?|mw|kva|amps?|amperes?)\b`)

// DeriveEnergyRelevance tags a permit from its free-text fields — typically
// description, work class and project name, in any order. Empty parts are
// fine.
//
// Output is deterministic for given inputs: tags and matched evidence are
// sorted, and overlapping keyword hits ("battery" inside "battery energy
// storage") are collapsed to the longest so one phrase is one piece of
// evidence.
func DeriveEnergyRelevance(parts ...string) EnergyRelevance {
	haystack := " " + strings.ToLower(field.Norm(strings.Join(parts, " "))) + " "

	tagSet := map[string]bool{}
	var matched []string

	for tag, keywords := range energyKeywords {
		hits := collapseMatches(haystack, keywords)
		if len(hits) == 0 {
			continue
		}
		tagSet[tag] = true
		matched = append(matched, hits...)
	}

	for _, m := range quantityRe.FindAllStringSubmatch(haystack, -1) {
		value, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64)
		if err != nil {
			continue
		}
		var tag string
		switch unit := m[2]; {
		case strings.HasPrefix(unit, "megawatt"), unit == "mw":
			if value >= MinHighPowerMW {
				tag = TagHighPower
			}
		case unit == "kva":
			if value >= MinHighPowerKVA {
				tag = TagHighPower
			}
		default: // amps / amperes
			if value >= MinLargeServiceAmps {
				tag = TagLargeElecService
			}
		}
		if tag != "" {
			tagSet[tag] = true
			matched = append(matched, fmt.Sprintf("%s %s", m[1], m[2]))
		}
	}

	if len(tagSet) == 0 {
		return EnergyRelevance{}
	}
	out := EnergyRelevance{Tags: make([]string, 0, len(tagSet)), Matched: dedupeSorted(matched)}
	for tag := range tagSet {
		out.Tags = append(out.Tags, tag)
	}
	sort.Strings(out.Tags)
	return out
}

// collapseMatches returns the keywords present in haystack, collapsed so that
// a keyword contained in an already-matched longer one is dropped: "battery"
// and "battery energy storage" are one piece of evidence, not two.
func collapseMatches(haystack string, keywords []string) []string {
	var hits []string
	for _, k := range keywords {
		if strings.Contains(haystack, k) {
			hits = append(hits, k)
		}
	}
	sort.Slice(hits, func(i, j int) bool { return len(hits[i]) > len(hits[j]) })
	var kept []string
	for _, h := range hits {
		redundant := false
		for _, k := range kept {
			if strings.Contains(k, h) {
				redundant = true
				break
			}
		}
		if !redundant {
			kept = append(kept, h)
		}
	}
	return kept
}

// dedupeSorted sorts and de-duplicates the evidence list.
func dedupeSorted(in []string) []string {
	sort.Strings(in)
	out := in[:0]
	for i, s := range in {
		if i == 0 || s != in[i-1] {
			out = append(out, s)
		}
	}
	return out
}
