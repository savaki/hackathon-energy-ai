package counties

import (
	"regexp"
	"slices"
	"strings"
)

// EnergyRuleSet names the vocabulary [DeriveEnergySignals] applies. It is
// stamped on every [EnergySignals] value so rows produced by different
// vintages of the rules are distinguishable, and widening the vocabulary is a
// visible schema event rather than a silent shift in what the field means.
const EnergyRuleSet = "county-energy-v1"

// Signal family names. Each is a *lexical* signal — the item's published text
// used one of a short list of phrases — and nothing more.
const (
	// SignalDataCenter matches data-center and hyperscale vocabulary.
	SignalDataCenter = "data_center"
	// SignalGridInfrastructure matches substations, transmission lines,
	// switchyards and named voltages.
	SignalGridInfrastructure = "grid_infrastructure"
	// SignalInterconnection matches interconnection and grid-connection
	// vocabulary.
	SignalInterconnection = "interconnection"
	// SignalGeneration matches power plants, generation and battery storage.
	SignalGeneration = "generation_storage"
	// SignalTaxIncentive matches reinvestment zones and the Chapter 312/380/381
	// abatement vocabulary — the venue where a Texas data-center deal first
	// becomes a public document.
	SignalTaxIncentive = "tax_incentive"
	// SignalWaterAgreement matches water supply and purchase agreements.
	SignalWaterAgreement = "water_agreement"
	// SignalRoadUse matches road-use and haul-route agreements, the standard
	// county instrument for heavy construction traffic.
	SignalRoadUse = "road_use"
	// SignalMegawatt matches megawatt figures.
	SignalMegawatt = "megawatt"
)

// EnergySignals is a derived, clearly-labelled keyword match over an agenda
// item's published text.
//
// It is deliberately not a score or a classification. It says "these phrases
// appeared in text the clerk published", which is a fact about the text;
// deciding what the item *means* is downstream product work. Derived is always
// true and serialised on every row so a reader of one row in isolation cannot
// mistake this for published data.
type EnergySignals struct {
	// Derived is always true.
	Derived bool `json:"derived"`
	// RuleSet is [EnergyRuleSet], the vocabulary that produced the matches.
	RuleSet string `json:"rule_set"`
	// Signals holds the family names that fired, sorted, de-duplicated. Empty
	// (not nil) when nothing matched, so the field round-trips as a JSON array
	// and the content hash of an unchanged item is stable.
	Signals []string `json:"signals"`
	// Terms holds the canonical term labels that matched, sorted,
	// de-duplicated — the evidence behind Signals, so a consumer can see WHY
	// an item was tagged without re-running the rules. A term list, not a
	// boolean, is the contract: precision disputes are settled by reading it.
	Terms []string `json:"terms"`
}

// Matched reports whether any signal fired.
func (s EnergySignals) Matched() bool { return len(s.Signals) > 0 }

// energyTerm is one canonical term and the pattern that detects it.
type energyTerm struct {
	// label is what goes into [EnergySignals.Terms].
	label string
	re    *regexp.Regexp
}

// energyRule is one signal family and its terms.
type energyRule struct {
	signal string
	terms  []energyTerm
}

// phrase builds a case-insensitive pattern with word boundaries at both ends,
// tolerating a space or hyphen at each word break and an optional plural "s".
// "data center", "data-center" and "datacenters" are the same phrase to a
// county clerk.
func phrase(words ...string) *regexp.Regexp {
	parts := make([]string, len(words))
	for i, w := range words {
		parts[i] = regexp.QuoteMeta(w)
	}
	return regexp.MustCompile(`(?i)\b` + strings.Join(parts, `[\s\-]*`) + `s?\b`)
}

// term pairs a canonical label with the phrase pattern built from its words.
func term(label string, words ...string) energyTerm {
	return energyTerm{label: label, re: phrase(words...)}
}

// energyRules is the whole vocabulary. It is deliberately short and deliberately
// specific, because the corpus punishes loose matching — all failure cases
// below were observed live in Harris County agendas on 2026-08-08:
//
//   - "abatement" alone is NOT a term: the Commissioners Court runs a
//     "Neighborhood Nuisance Abatement Program" and a "Lead-Based Paint
//     Abatement Program". Only "tax abatement" and the chapter numbers count.
//   - "water" alone is NOT a term: agendas are full of water line easements,
//     water plants and bottled-water contracts. Only agreement-shaped water
//     phrases count.
//   - bare "MW" is NOT a term: every purchasing item carries an "MWBE
//     Contracted Goal". A megawatt match requires a number in front, and
//     \bMW\b (which "MWBE" survives as a longer word) on top.
//   - "development agreement" alone is NOT a term anywhere: counties sign
//     them for subdivisions weekly. The Chapter 380/381 patterns require the
//     chapter number.
var energyRules = []energyRule{
	{SignalDataCenter, []energyTerm{
		term("data center", "data", "center"),
		term("data centre", "data", "centre"),
		term("hyperscale", "hyperscale"),
		term("server farm", "server", "farm"),
		term("colocation facility", "colocation", "facility"),
	}},
	{SignalGridInfrastructure, []energyTerm{
		term("substation", "substation"),
		term("switchyard", "switchyard"),
		term("transmission line", "transmission", "line"),
		term("transmission facilities", "transmission", "facilities"),
		term("high-voltage", "high", "voltage"),
		{label: "kV rating", re: regexp.MustCompile(`(?i)\b\d{2,3}(?:\.\d+)?[\s\-]*kV\b`)},
	}},
	{SignalInterconnection, []energyTerm{
		term("interconnection", "interconnection"),
		term("grid connection", "grid", "connection"),
	}},
	{SignalGeneration, []energyTerm{
		term("power plant", "power", "plant"),
		term("power generation", "power", "generation"),
		term("electric generation", "electric", "generation"),
		term("gas-fired", "gas", "fired"),
		term("battery storage", "battery", "storage"),
		term("battery energy storage", "battery", "energy", "storage"),
		term("energy storage system", "energy", "storage", "system"),
		term("solar farm", "solar", "farm"),
		term("solar facility", "solar", "facility"),
		term("wind farm", "wind", "farm"),
		term("peaker", "peaker"),
	}},
	{SignalTaxIncentive, []energyTerm{
		term("reinvestment zone", "reinvestment", "zone"),
		term("tax abatement", "tax", "abatement"),
		term("Chapter 312", "chapter", "312"),
		term("Chapter 380", "chapter", "380"),
		term("Chapter 381", "chapter", "381"),
		{label: "312 agreement", re: regexp.MustCompile(`(?i)\b312[\s\-]*agreement\b`)},
		{label: "380 agreement", re: regexp.MustCompile(`(?i)\b380[\s\-]*agreement\b`)},
		{label: "381 agreement", re: regexp.MustCompile(`(?i)\b381[\s\-]*agreement\b`)},
	}},
	{SignalWaterAgreement, []energyTerm{
		term("water agreement", "water", "agreement"),
		term("water supply agreement", "water", "supply", "agreement"),
		term("water purchase agreement", "water", "purchase", "agreement"),
		term("water services agreement", "water", "services", "agreement"),
		term("groundwater reduction plan", "groundwater", "reduction", "plan"),
	}},
	{SignalRoadUse, []energyTerm{
		term("road use agreement", "road", "use", "agreement"),
		term("road maintenance agreement", "road", "maintenance", "agreement"),
		term("road repair agreement", "road", "repair", "agreement"),
		term("haul route", "haul", "route"),
		term("overweight vehicle", "overweight", "vehicle"),
	}},
	{SignalMegawatt, []energyTerm{
		term("megawatt", "megawatt"),
		{label: "MW figure", re: regexp.MustCompile(`(?i)\b\d[\d,]*(?:\.\d+)?[\s\-]*MW\b`)},
	}},
}

// DeriveEnergySignals returns the signals raised by the supplied texts, which
// for an agenda item are its title, the clerk's notes and the matter name.
//
// Matching is on whole words and specific phrases; see [energyRules] for the
// precision cases that shaped the vocabulary. The multi-word phrase "water
// supply agreement" also matches the shorter "water agreement" rule's shape
// only when the literal words appear adjacently — "water line easement" fires
// nothing.
func DeriveEnergySignals(texts ...string) EnergySignals {
	joined := strings.Join(texts, "\n")
	signals := make([]string, 0, 2)
	terms := make([]string, 0, 4)
	for _, rule := range energyRules {
		fired := false
		for _, t := range rule.terms {
			if t.re.MatchString(joined) {
				fired = true
				if !slices.Contains(terms, t.label) {
					terms = append(terms, t.label)
				}
			}
		}
		if fired {
			signals = append(signals, rule.signal)
		}
	}
	slices.Sort(signals)
	slices.Sort(terms)
	return EnergySignals{Derived: true, RuleSet: EnergyRuleSet, Signals: signals, Terms: terms}
}
