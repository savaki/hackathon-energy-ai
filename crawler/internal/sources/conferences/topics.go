package conferences

import (
	"html"
	"regexp"
	"slices"
	"strings"
)

// TopicRuleSet names the keyword rule set [DeriveTopicSignals] applies. It is
// stamped on every [TopicSignals] value so a consumer can tell rows produced by
// different vintages of the rules apart, and so widening the vocabulary is a
// visible schema event rather than a silent shift in what the field means.
const TopicRuleSet = "keyword-v1"

// Topic signal names. Each is a *lexical* signal — the session's published text
// used one of a small list of phrases — and nothing more.
const (
	// TopicDataCentre matches data-centre and hyperscale vocabulary.
	TopicDataCentre = "data_centre"
	// TopicBehindTheMeter matches behind-the-meter and on-site generation.
	TopicBehindTheMeter = "behind_the_meter"
	// TopicGasToPower matches gas-to-power and gas-fired generation.
	TopicGasToPower = "gas_to_power"
	// TopicInterconnection matches interconnection and grid-connection queues.
	TopicInterconnection = "interconnection"
	// TopicLargeLoad matches large-load and demand-growth vocabulary.
	TopicLargeLoad = "large_load"
	// TopicAICompute matches AI and compute-demand vocabulary, which in this
	// domain is nearly always a proxy for data-centre load.
	TopicAICompute = "ai_compute"
)

// TopicSignals is a derived, clearly-labelled keyword match over a session's
// published title, abstract and track names.
//
// It is deliberately not a score, a classification or a probability. It says
// "these phrases appeared in text the organiser published", which is a fact
// about the text; turning that into a judgement about the session is downstream
// product work and does not belong in a crawler. Derived is always true and is
// serialised on every row rather than being left to a reader's knowledge of
// which columns are computed.
type TopicSignals struct {
	// Derived is always true. It is present in the JSON so a consumer reading
	// a row in isolation cannot mistake this for published data.
	Derived bool `json:"derived"`
	// RuleSet is [TopicRuleSet], the vocabulary that produced Matched.
	RuleSet string `json:"rule_set"`
	// Matched holds the signal names that fired, sorted, without duplicates.
	// Empty (not nil) when nothing matched, so the field always round-trips as
	// a JSON array and the content hash of an unchanged session is stable.
	Matched []string `json:"matched"`
}

// topicRule is one signal and the patterns that raise it.
type topicRule struct {
	name     string
	patterns []*regexp.Regexp
}

// phrase builds a case-insensitive pattern with word boundaries at both ends,
// tolerating a space or a hyphen wherever the phrase has a word break, and an
// optional plural "s" at the end.
//
// Both allowances come from live titles. "data centre", "data-centre" and
// "datacentre" are the same phrase to a conference programme, and the session
// that motivated this rule is called "Decarbonising power, LNG & data centres"
// — plural, which a bare \b after "centre" refuses.
func phrase(words ...string) *regexp.Regexp {
	parts := make([]string, len(words))
	for i, w := range words {
		parts[i] = regexp.QuoteMeta(w)
	}
	return regexp.MustCompile(`(?i)\b` + strings.Join(parts, `[\s\-]*`) + `s?\b`)
}

// topicRules is the whole vocabulary. It is intentionally short: a long list
// invites the illusion that this is a classifier.
var topicRules = []topicRule{
	{TopicDataCentre, []*regexp.Regexp{
		phrase("data", "centre"), phrase("data", "center"),
		phrase("hyperscale"), phrase("hyperscaler"), phrase("colocation"),
	}},
	{TopicBehindTheMeter, []*regexp.Regexp{
		phrase("behind", "the", "meter"),
		regexp.MustCompile(`(?i)\bBTM\b`),
		phrase("on", "site", "generation"),
		phrase("islanded"), phrase("off", "grid"),
	}},
	{TopicGasToPower, []*regexp.Regexp{
		phrase("gas", "to", "power"),
		phrase("gas", "fired"),
		phrase("combined", "cycle"),
		phrase("reciprocating", "engine"),
		phrase("gas", "turbine"),
		phrase("peaker"),
	}},
	{TopicInterconnection, []*regexp.Regexp{
		phrase("interconnection"), phrase("interconnect"),
		phrase("grid", "connection"),
		phrase("queue", "reform"),
		phrase("transmission", "planning"),
	}},
	{TopicLargeLoad, []*regexp.Regexp{
		phrase("large", "load"), phrase("load", "growth"),
		phrase("demand", "growth"), phrase("demand", "surge"),
		phrase("power", "surge"), phrase("electrification"),
	}},
	{TopicAICompute, []*regexp.Regexp{
		phrase("artificial", "intelligence"),
		regexp.MustCompile(`(?i)\bAI\b`),
		phrase("machine", "learning"),
		phrase("compute", "demand"),
	}},
}

// DeriveTopicSignals returns the signals raised by the supplied texts, which
// are typically a session's title, abstract and track names.
//
// Input is HTML-stripped and entity-decoded first: Gastech abstracts arrive as
// HTML, and a phrase split across a tag boundary ("data<em>&nbsp;</em>centres")
// would otherwise be missed.
//
// Matching is on whole words. That matters more than it sounds: "BTM" as a
// substring hits "submtitle" typos and "AI" hits "chain", "said" and "detail",
// which would raise a signal on most of the corpus and make the field useless.
func DeriveTopicSignals(texts ...string) TopicSignals {
	joined := StripHTML(strings.Join(texts, "\n"))
	matched := make([]string, 0, len(topicRules))
	for _, rule := range topicRules {
		for _, re := range rule.patterns {
			if re.MatchString(joined) {
				matched = append(matched, rule.name)
				break
			}
		}
	}
	slices.Sort(matched)
	return TopicSignals{Derived: true, RuleSet: TopicRuleSet, Matched: matched}
}

// tagPattern matches an HTML tag. The abstracts here are publisher-authored
// rich text, not a document that needs a real parser: a tag strip plus entity
// decoding is the right amount of machinery, and running html.Parse over every
// abstract would cost 15-20x the source bytes in DOM for no gain.
var tagPattern = regexp.MustCompile(`(?s)<[^>]*>`)

// whitespaceRun collapses the runs a tag strip leaves behind.
var whitespaceRun = regexp.MustCompile(`\s+`)

// StripHTML turns publisher rich text into plain text: tags become spaces (not
// nothing, or "Line1<br>Line2" welds into "Line1Line2"), entities are decoded,
// and whitespace is collapsed.
//
// It is exported because the abstract stored on a [SessionRecord] goes through
// it too — an abstract full of markup is not something a downstream consumer
// should each have to clean.
func StripHTML(s string) string {
	if s == "" {
		return ""
	}
	s = tagPattern.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	// Non-breaking spaces survive entity decoding as U+00A0 and would defeat
	// the \s+ collapse and the \b boundaries alike.
	s = strings.NewReplacer(" ", " ", " ", " ", " ", " ").Replace(s)
	return strings.TrimSpace(whitespaceRun.ReplaceAllString(s, " "))
}
