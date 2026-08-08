package oempress

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// OrderRuleSet names the keyword rule set [DeriveOrderSignals] applies. It is
// stamped on every [OrderSignals] value so rows produced by different vintages
// of the rules are distinguishable, and so widening the vocabulary is a
// visible schema event rather than a silent shift in what the field means.
const OrderRuleSet = "order-keywords-v1"

// Order signal names. Each is a *lexical* signal — the release's published
// text used one of a small list of phrases — and nothing more. Ranking a
// release as "probably an equipment order" from these is downstream product
// work; the crawler only records which phrases appeared so that ranking never
// has to re-read the HTML.
const (
	// SignalOrder matches order/ordered vocabulary. Beware its reach: "in
	// order to" fires it too, which is the price of a lexical rule and why
	// this is a signal, not a classification.
	SignalOrder = "order"
	// SignalAward matches award/awarded vocabulary.
	SignalAward = "award"
	// SignalContract matches contract vocabulary.
	SignalContract = "contract"
	// SignalFID matches FID and "final investment decision".
	SignalFID = "fid"
	// SignalGasTurbine matches gas-turbine and aeroderivative vocabulary.
	SignalGasTurbine = "gas_turbine"
	// SignalHRSG matches HRSG and "heat recovery steam generator".
	SignalHRSG = "hrsg"
	// SignalTransformer matches transformer and switchgear vocabulary.
	SignalTransformer = "transformer"
	// SignalDataCenter matches data-centre and hyperscale vocabulary.
	SignalDataCenter = "data_center"
	// SignalCombinedCycle matches combined-cycle vocabulary.
	SignalCombinedCycle = "combined_cycle"
)

// OrderSignals is a derived, clearly-labelled keyword match over a press
// release's title, dek and body.
//
// It is deliberately not a score or a probability. Derived is always true and
// is serialised on every row rather than being left to a reader's knowledge of
// which columns are computed.
type OrderSignals struct {
	// Derived is always true. It is present in the JSON so a consumer reading
	// a row in isolation cannot mistake this for published data.
	Derived bool `json:"derived"`
	// RuleSet is [OrderRuleSet], the vocabulary that produced Matched.
	RuleSet string `json:"rule_set"`
	// Matched holds the signal names that fired, sorted, without duplicates.
	// Empty (not nil) when nothing matched, so the field always round-trips
	// as a JSON array and the content hash of an unchanged release is stable.
	Matched []string `json:"matched"`
	// CapacityMW holds every megawatt figure the text states, in document
	// order, de-duplicated, with GW converted to MW. "163.4 MW" yields 163.4;
	// "2.6 gigawatts" yields 2600. Empty (not nil) when the text names no
	// capacity. Which figure is the order's — versus a fleet total or a
	// country statistic — is a judgement this field does not make.
	CapacityMW []float64 `json:"capacity_mw"`
}

// orderRule is one signal and the patterns that raise it.
type orderRule struct {
	name     string
	patterns []*regexp.Regexp
}

// phrase builds a case-insensitive pattern with word boundaries at both ends,
// tolerating a space or a hyphen wherever the phrase has a word break, and an
// optional plural "s" at the end. "combined cycle", "combined-cycle" and
// "combined&nbsp;cycle" (after HTML stripping) are the same phrase to a press
// office.
func phrase(words ...string) *regexp.Regexp {
	parts := make([]string, len(words))
	for i, w := range words {
		parts[i] = regexp.QuoteMeta(w)
	}
	return regexp.MustCompile(`(?i)\b` + strings.Join(parts, `[\s\-]*`) + `s?\b`)
}

// orderRules is the whole vocabulary. It is intentionally short: a long list
// invites the illusion that this is a classifier, and the point of the field
// is that a downstream ranker can extend its own vocabulary without another
// crawl.
var orderRules = []orderRule{
	{SignalOrder, []*regexp.Regexp{
		regexp.MustCompile(`(?i)\border(s|ed)?\b`),
	}},
	{SignalAward, []*regexp.Regexp{
		regexp.MustCompile(`(?i)\baward(s|ed)?\b`),
	}},
	{SignalContract, []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bcontract(s|ed)?\b`),
	}},
	{SignalFID, []*regexp.Regexp{
		regexp.MustCompile(`\bFID\b`),
		phrase("final", "investment", "decision"),
	}},
	{SignalGasTurbine, []*regexp.Regexp{
		phrase("gas", "turbine"),
		phrase("aeroderivative"),
	}},
	{SignalHRSG, []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bHRSGs?\b`),
		phrase("heat", "recovery", "steam", "generator"),
	}},
	{SignalTransformer, []*regexp.Regexp{
		phrase("transformer"),
		phrase("switchgear"),
	}},
	{SignalDataCenter, []*regexp.Regexp{
		phrase("data", "center"), phrase("data", "centre"),
		phrase("hyperscale"), phrase("hyperscaler"),
	}},
	{SignalCombinedCycle, []*regexp.Regexp{
		phrase("combined", "cycle"),
	}},
}

// capacityPattern matches a stated generation capacity: a number (with
// optional thousands separators and decimal part) followed by a megawatt or
// gigawatt unit, either abbreviated or spelled out. The word boundary after
// the unit keeps "MWh" (an energy, not a capacity) from matching.
var capacityPattern = regexp.MustCompile(`(?i)\b(\d{1,3}(?:,\d{3})*(?:\.\d+)?|\d+(?:\.\d+)?)[\s\-]*(MW|megawatts?|GW|gigawatts?)\b`)

// DeriveOrderSignals returns the signals raised by the supplied texts, which
// are typically a release's title, dek and body — already HTML-stripped by the
// parse stage.
//
// Matching is on whole words: "AI"-style substring accidents ("award" inside
// "awardee" is fine, but "MW" inside "MWh" is not) are what the boundaries and
// the unit rule exist to prevent.
func DeriveOrderSignals(texts ...string) OrderSignals {
	joined := StripHTML(strings.Join(texts, "\n"))
	matched := make([]string, 0, len(orderRules))
	for _, rule := range orderRules {
		for _, re := range rule.patterns {
			if re.MatchString(joined) {
				matched = append(matched, rule.name)
				break
			}
		}
	}
	slices.Sort(matched)
	return OrderSignals{
		Derived:    true,
		RuleSet:    OrderRuleSet,
		Matched:    matched,
		CapacityMW: extractCapacityMW(joined),
	}
}

// extractCapacityMW returns every MW figure stated in the text, in document
// order, exact duplicates removed, GW converted to MW. The slice is empty, not
// nil, so an unchanged payload hashes identically run to run.
func extractCapacityMW(text string) []float64 {
	out := make([]float64, 0, 4)
	seen := map[float64]struct{}{}
	for _, m := range capacityPattern.FindAllStringSubmatch(text, -1) {
		num := strings.ReplaceAll(m[1], ",", "")
		v, err := strconv.ParseFloat(num, 64)
		if err != nil {
			continue
		}
		unit := strings.ToLower(m[2])
		if strings.HasPrefix(unit, "g") {
			v *= 1000
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
