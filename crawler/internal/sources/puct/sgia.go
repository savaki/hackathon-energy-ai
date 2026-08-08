package puct

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// Confidence levels reported by [ParseSGIA]. They describe how much of the
// result was read off the text versus inferred, and exist so a downstream
// consumer can require "high" for an automated claim while still keeping the
// rest for review.
const (
	// ConfidenceHigh means both parties were named in the description and the
	// split point was unambiguous.
	ConfidenceHigh = "high"
	// ConfidenceMedium means one party came from the filing party column, or
	// the split point had more than one candidate.
	ConfidenceMedium = "medium"
	// ConfidenceLow means the parties were inferred from an abbreviation
	// prefix, or only the agreement type could be identified.
	ConfidenceLow = "low"
)

// Agreement kinds, from most to least specific.
const (
	// KindSGIA is an ERCOT Standard Generation Interconnection Agreement.
	KindSGIA = "sgia"
	// KindGenerationIA is a generation interconnection agreement that does not
	// call itself "standard".
	KindGenerationIA = "generation_interconnection_agreement"
	// KindInterconnectionAgreement is an interconnection agreement whose
	// description does not say it concerns generation. Transmission-to-
	// transmission agreements land here.
	KindInterconnectionAgreement = "interconnection_agreement"
)

// Agreement is the structured form of an interconnection-agreement filing
// description.
//
// Field population depends on Confidence: at [ConfidenceHigh] both TDU and
// Generator were read from the description; at [ConfidenceMedium] one of them
// came from the filing party column; at [ConfidenceLow] Generator may be empty
// because the description named an agreement without naming a counterparty.
type Agreement struct {
	// TDU is the transmission or distribution utility side of the agreement.
	TDU string `json:"tdu,omitempty"`
	// Generator is the generating entity — the reason this source is
	// interesting. Empty when the description named no counterparty.
	Generator string `json:"generator,omitempty"`
	// ProjectName is the project the agreement covers, when the description
	// carries one as a trailing parenthetical or a trailing " - " suffix,
	// e.g. "(Arroyo Storage)".
	ProjectName string `json:"project_name,omitempty"`

	// IsAmendment is true for any amendment, restatement or revision.
	IsAmendment bool `json:"is_amendment"`
	// AmendmentNumber is the amendment ordinal, 1-based. Zero when the
	// description marks an amendment without numbering it.
	AmendmentNumber int `json:"amendment_number,omitempty"`
	// AmendmentForm records which spelling matched, e.g. "amendment_no",
	// "ordinal_amended_and_restated", "revised". Useful for auditing the
	// parser against new spellings the agency invents.
	AmendmentForm string `json:"amendment_form,omitempty"`

	// Kind is one of KindSGIA, KindGenerationIA, KindInterconnectionAgreement.
	Kind string `json:"kind"`
	// Confidence is ConfidenceHigh, ConfidenceMedium or ConfidenceLow.
	Confidence string `json:"confidence"`
	// Ambiguous is true when the party split had more than one candidate
	// separator, so TDU and Generator are a best guess rather than a reading.
	// Reported rather than hidden: entity names legitimately contain "and".
	Ambiguous bool `json:"ambiguous,omitempty"`
	// Swapped is true when the parties appeared generator-first and were
	// reordered because the second party is a recognised utility. The source
	// does not guarantee TDU-first order.
	Swapped bool `json:"swapped,omitempty"`
	// MatchedPattern names the extraction rule that fired, for auditing.
	MatchedPattern string `json:"matched_pattern"`
}

// KnownTDUAbbreviations are the short forms transmission and distribution
// utilities use in the dash-prefixed filing descriptions ("ETT-Inertia Project
// LLC ERCOT SGIA"). The dash form is only accepted when the prefix appears
// here, because a bare hyphen is far too common inside project names to treat
// as a separator on its own.
var KnownTDUAbbreviations = []string{
	"AEP", "AEPTX", "AEP TX", "AEP TCC", "AEP TNC", "AEPSC",
	"TCC", "TNC", "TNMP", "ETT", "CNP", "CEHE", "CENTERPOINT",
	"ONCOR", "LCRA", "LCRA TSC", "BRAZOS", "BRAZOS ELECTRIC",
	"SHARYLAND", "WETT", "GP&L", "BTU", "DME", "CPS", "STEC",
	"LONE STAR", "CROSS TEXAS", "RAYBURN",
}

// tduNameFragments are substrings that identify a transmission or distribution
// utility by name. Used to detect that a description listed the parties
// generator-first, which the source does not do consistently.
var tduNameFragments = []string{
	"ONCOR", "CENTERPOINT", "AEP TEXAS", "AEP SERVICE",
	"TEXAS-NEW MEXICO POWER", "TEXAS NEW MEXICO POWER", "TNMP",
	"SHARYLAND", "ELECTRIC TRANSMISSION TEXAS", "LCRA",
	"BRAZOS ELECTRIC", "CPS ENERGY", "CITY PUBLIC SERVICE",
	"AUSTIN ENERGY", "WIND ENERGY TRANSMISSION TEXAS",
	"LONE STAR TRANSMISSION", "CROSS TEXAS TRANSMISSION",
	"RAYBURN COUNTRY", "BRYAN TEXAS UTILITIES", "GARLAND",
	"TRANSMISSION SERVICES CORP", "TRANSMISSION SERVICES CORPORATION",
	"SOUTH TEXAS ELECTRIC COOPERATIVE",
}

// IsTDU reports whether a party name looks like a transmission or distribution
// utility rather than a generator. Matching is a case-insensitive substring
// test against [tduNameFragments]; it is a heuristic used only to decide
// whether a "between A and B" pair was listed generator-first.
func IsTDU(name string) bool {
	u := strings.ToUpper(field.Norm(name))
	if u == "" {
		return false
	}
	for _, f := range tduNameFragments {
		if strings.Contains(u, f) {
			return true
		}
	}
	return false
}

// ordinalWords maps the ordinal spellings that appear in filing descriptions to
// their numeric value.
var ordinalWords = map[string]int{
	"first": 1, "second": 2, "third": 3, "fourth": 4, "fifth": 5,
	"sixth": 6, "seventh": 7, "eighth": 8, "ninth": 9, "tenth": 10,
	"one": 1, "two": 2, "three": 3, "four": 4, "five": 5,
	"six": 6, "seven": 7, "eight": 8, "nine": 9, "ten": 10,
}

// ParseOrdinal converts an ordinal token to its numeric value. It accepts the
// spelled forms ("first" … "tenth"), the cardinal forms the agency also uses
// ("one" … "ten", as in "AMENDMENT ONE TO …"), and the numeric forms "2nd",
// "3RD", "4". ok is false for anything else.
func ParseOrdinal(s string) (int, bool) {
	t := strings.ToLower(strings.TrimSpace(s))
	if t == "" {
		return 0, false
	}
	if n, ok := ordinalWords[t]; ok {
		return n, true
	}
	t = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(
		t, "st"), "nd"), "rd"), "th")
	n, err := strconv.Atoi(t)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

var (
	// Agreement-type gates. AGREEMENT is bounded so that the plural
	// "INTERCONNECTION AGREEMENTS" in the docket's own control-number request
	// form does not read as an agreement filing.
	reInterconnectionAgreement = regexp.MustCompile(`(?i)\bINTERCONNECTION\s+AGREEMENT\b`)
	reSGIAWord                 = regexp.MustCompile(`(?i)\bSGIA\b`)
	reIAWord                   = regexp.MustCompile(`(?i)\bIA\b`)
	reStandardGeneration       = regexp.MustCompile(`(?i)\bSTANDARD\s+GENERATION\s+INTERCONNECTION\s+AGREEMENT\b`)
	reGenerationIA             = regexp.MustCompile(`(?i)\bGENERATION\s+INTERCONNECTION\s+AGREEMENT\b`)

	// Administrative filings that mention agreements without being one.
	reAdministrative = regexp.MustCompile(`(?i)\b(CONTROL\s+NUMBER\s+REQUEST|MOVED\s+TO\s+PROJECT|` +
		`NOTICE\s+OF\s+APPROVAL|ORDER\s+(NO\.?\s*\d+|APPROVING)|PROOF\s+OF\s+NOTICE|` +
		`COMMISSION\s+STAFF'?S?\s+RECOMMENDATION)\b`)

	// Amendment spellings. \s* rather than \s+ before TO absorbs the real
	// source typo "FIFTH AMENDMENTTO INTERCONNECTION AGREEMENT BETWEEN …".
	reAmendmentNo      = regexp.MustCompile(`(?i)\bAMENDMENT\s+NO\.?\s*(\d+)\b`)
	reAmendmentOrdinal = regexp.MustCompile(`(?i)\bAMENDMENT\s+([A-Za-z]+|\d+(?:ST|ND|RD|TH)?)\s*TO\b`)
	reOrdinalAmendment = regexp.MustCompile(`(?i)\b([A-Za-z]+|\d+(?:ST|ND|RD|TH)?)\s+AMENDMENT\s*TO\b`)
	// reBareAmendment catches "AMENDMENT TO THE INTERCONNECTION AGREEMENT",
	// which carries no ordinal and no preceding word, so neither
	// reAmendmentOrdinal nor reOrdinalAmendment can match it. It occurs in the
	// live docket and was previously read as an original agreement.
	reBareAmendment     = regexp.MustCompile(`(?i)^\W*AMENDMENT\s*TO\b`)
	reAmendedRestated   = regexp.MustCompile(`(?i)\b(?:([A-Za-z]+|\d+(?:ST|ND|RD|TH)?)\s+)?AMENDED\s+AND\s+RESTATED\b`)
	reRevised           = regexp.MustCompile(`(?i)\bREVISED\b`)
	reBetweenAmong      = regexp.MustCompile(`(?i)\b(BETWEEN|AMONG)\b`)
	reWithSeparator     = regexp.MustCompile(`(?i)(\bWITH\b|\bW/)`)
	reTrailingParen     = regexp.MustCompile(`\s*\(([^()]*)\)\s*$`)
	reTrailingDashName  = regexp.MustCompile(`\s+-\s+([^-]+)$`)
	reAgreementTrailing = regexp.MustCompile(`(?i)\s*\b((?:THE\s+)?(?:ERCOT\s+)?(?:REVISED\s+)?(?:STANDARD\s+)?` +
		`(?:GENERATION\s+)?(?:INTERCONNECTION\s+AGREEMENT|SGIA|IA)\b.*)$`)
)

// ParseSGIA extracts the parties from an interconnection-agreement filing
// description.
//
// filingParty is the Party / Filing Party column of the same row. It supplies
// the utility side for the "AGREEMENT WITH {generator}" form, where the
// description names only the counterparty.
//
// ok is false for filings that are not interconnection agreements — complaints,
// status reports, the docket's own control-number request form — so callers can
// emit a plain filing record for those and an [InterconnectionAgreement] record
// only for real agreements.
//
// The description formats are not standardised. Roughly 80% of docket 35077
// uses "between {TDU} and {GENERATOR}"; the rest use "AMONG", "WITH", "W/", a
// dash-prefixed abbreviation, or name no counterparty at all. Every form found
// in the live docket has a case in sgia_test.go. Where a reading is uncertain
// the result says so via Ambiguous, Swapped and Confidence rather than
// presenting a guess as a fact.
func ParseSGIA(description, filingParty string) (Agreement, bool) {
	s := field.Norm(description)
	if s == "" {
		return Agreement{}, false
	}

	// Gate 1: administrative filings that merely mention agreements.
	if reAdministrative.MatchString(s) {
		return Agreement{}, false
	}
	// Gate 2: something must identify this as an agreement.
	if !reInterconnectionAgreement.MatchString(s) &&
		!reSGIAWord.MatchString(s) && !reIAWord.MatchString(s) {
		return Agreement{}, false
	}

	a := Agreement{Kind: classifyKind(s)}
	party := field.Norm(filingParty)

	// Amendment markers are read from the text before the party separator, so
	// that an "AMENDED" inside a party name cannot be mistaken for one.
	prefix := s
	if loc := reBetweenAmong.FindStringIndex(s); loc != nil {
		prefix = s[:loc[0]]
	}
	applyAmendment(&a, prefix)

	switch {
	case extractBetween(&a, s, party):
	case extractWith(&a, s, party):
	case extractDash(&a, s):
	default:
		// The description says "interconnection agreement" but names no
		// counterparty, e.g. "AMENDMENT ONE TO ERCOT STANDARD GENERATION
		// INTERCONNECTION AGREEMENT". The filing is still real and the filer
		// is still known, so it is emitted at low confidence rather than
		// dropped.
		a.TDU = party
		a.Confidence = ConfidenceLow
		a.MatchedPattern = "keyword-only"
	}

	finalise(&a)
	return a, true
}

// classifyKind picks the most specific agreement kind the text supports.
func classifyKind(s string) string {
	switch {
	case reStandardGeneration.MatchString(s) || reSGIAWord.MatchString(s):
		return KindSGIA
	case reGenerationIA.MatchString(s):
		return KindGenerationIA
	default:
		return KindInterconnectionAgreement
	}
}

// applyAmendment records any amendment marker found in the description prefix.
// The spellings are far richer than "Amendment No. N": the live docket carries
// ordinal words, "AMENDED AND RESTATED" with and without an ordinal,
// "FIRST AMENDMENT TO", and at least one missing-space typo.
func applyAmendment(a *Agreement, prefix string) {
	if m := reAmendmentNo.FindStringSubmatch(prefix); m != nil {
		n, _ := strconv.Atoi(m[1])
		a.IsAmendment, a.AmendmentNumber, a.AmendmentForm = true, n, "amendment_no"
		return
	}
	if m := reAmendmentOrdinal.FindStringSubmatch(prefix); m != nil {
		if n, ok := ParseOrdinal(m[1]); ok {
			a.IsAmendment, a.AmendmentNumber, a.AmendmentForm = true, n, "amendment_ordinal"
			return
		}
	}
	if m := reOrdinalAmendment.FindStringSubmatch(prefix); m != nil {
		if n, ok := ParseOrdinal(m[1]); ok {
			a.IsAmendment, a.AmendmentNumber, a.AmendmentForm = true, n, "ordinal_amendment"
			return
		}
		// A non-ordinal word before AMENDMENT, e.g. "TECHNICAL AMENDMENT TO".
		a.IsAmendment, a.AmendmentForm = true, "amendment_unnumbered"
		return
	}
	if reBareAmendment.MatchString(prefix) {
		// "AMENDMENT TO THE INTERCONNECTION AGREEMENT" — an amendment that
		// numbers itself nowhere. AmendmentNumber stays zero, which the field
		// documents as "marked as an amendment without being numbered".
		a.IsAmendment, a.AmendmentForm = true, "amendment_unnumbered"
		return
	}
	if m := reAmendedRestated.FindStringSubmatch(prefix); m != nil {
		a.IsAmendment, a.AmendmentForm = true, "amended_and_restated"
		if n, ok := ParseOrdinal(m[1]); ok {
			a.AmendmentNumber = n
			a.AmendmentForm = "ordinal_amended_and_restated"
		} else {
			// "AMENDED AND RESTATED" with no ordinal is the first restatement.
			a.AmendmentNumber = 1
		}
		return
	}
	if reRevised.MatchString(prefix) {
		a.IsAmendment, a.AmendmentForm = true, "revised"
	}
}

// extractBetween handles "…between {A} and {B}" and "…among {A} and {B}".
func extractBetween(a *Agreement, s, party string) bool {
	loc := reBetweenAmong.FindStringIndex(s)
	if loc == nil {
		return false
	}
	keyword := strings.ToLower(s[loc[0]:loc[1]])
	region := strings.TrimSpace(s[loc[1]:])
	if region == "" {
		return false
	}

	cuts := andSplitPoints(region)
	if len(cuts) == 0 {
		// "between X" with no second party. Keep what was named and say so.
		a.TDU, a.Generator = party, region
		a.Confidence = ConfidenceLow
		a.MatchedPattern = keyword + "-nosplit"
		return true
	}
	cut := cuts[len(cuts)-1] // last depth-0 " and " wins; see andSplitPoints
	a.TDU = strings.TrimSpace(region[:cut.start])
	a.Generator = strings.TrimSpace(region[cut.end:])
	a.MatchedPattern = keyword + "-and"
	if len(cuts) > 1 {
		// A party name contains "and" — "acting by and through" is the common
		// case. The split is a best guess, so it is flagged, not hidden.
		a.Ambiguous = true
		a.Confidence = ConfidenceMedium
	} else {
		a.Confidence = ConfidenceHigh
	}
	return true
}

// extractWith handles "…AGREEMENT WITH {generator}" and the "W/{generator}"
// contraction, where only one party is named and the other is the filer.
func extractWith(a *Agreement, s, party string) bool {
	// Search only after the agreement keyword, so a "with" earlier in a title
	// cannot be mistaken for the separator.
	from := 0
	if loc := reInterconnectionAgreement.FindStringIndex(s); loc != nil {
		from = loc[1]
	} else if loc := reSGIAWord.FindStringIndex(s); loc != nil {
		from = loc[1]
	}
	loc := reWithSeparator.FindStringIndex(s[from:])
	if loc == nil {
		return false
	}
	other := strings.TrimSpace(s[from+loc[1]:])
	if other == "" {
		return false
	}
	a.TDU, a.Generator = party, other
	a.Confidence = ConfidenceMedium
	a.MatchedPattern = "with"
	return true
}

// extractDash handles "{TDU-abbreviation}-{generator} …AGREEMENT", e.g.
// "ETT-Inertia Project LLC ERCOT SGIA". Accepted only when the prefix is a
// known abbreviation, because hyphens are common inside project names.
func extractDash(a *Agreement, s string) bool {
	i := strings.IndexByte(s, '-')
	if i <= 0 || i >= len(s)-1 {
		return false
	}
	prefix := strings.TrimSpace(s[:i])
	if !isKnownAbbreviation(prefix) {
		return false
	}
	rest := strings.TrimSpace(s[i+1:])
	// Strip the trailing agreement boilerplate to leave the counterparty.
	if m := reAgreementTrailing.FindStringIndex(rest); m != nil {
		rest = strings.TrimSpace(rest[:m[0]])
	}
	if rest == "" {
		return false
	}
	a.TDU, a.Generator = prefix, rest
	a.Confidence = ConfidenceLow
	a.MatchedPattern = "dash-abbreviation"
	return true
}

// isKnownAbbreviation reports whether a dash prefix is a recognised utility
// short form.
func isKnownAbbreviation(s string) bool {
	u := strings.ToUpper(field.Norm(s))
	for _, k := range KnownTDUAbbreviations {
		if u == k {
			return true
		}
	}
	return false
}

// andCut is a candidate party separator.
type andCut struct{ start, end int }

// andSplitPoints returns every " and " in region that sits at parenthesis
// depth zero and outside quotes, in order.
//
// The last one is the separator, not the first. Live descriptions put "and"
// inside a party name — "the City of San Antonio acting by and through the
// City Public Service Board (CPS Energy) and Padua Grid, LLC" — so splitting
// on the first occurrence yields "the City of San Antonio acting by" as the
// utility. Multiple candidates are reported so the caller can flag the result
// as ambiguous instead of presenting the guess as a reading.
func andSplitPoints(region string) []andCut {
	var out []andCut
	depth, inQuote := 0, false
	r := []rune(region)
	for i := 0; i < len(r); i++ {
		switch r[i] {
		case '(', '[':
			if !inQuote {
				depth++
			}
			continue
		case ')', ']':
			if !inQuote && depth > 0 {
				depth--
			}
			continue
		case '"', '“', '”':
			inQuote = !inQuote
			continue
		}
		if depth != 0 || inQuote {
			continue
		}
		if !isWordBoundaryBefore(r, i) {
			continue
		}
		if i+3 > len(r) {
			continue
		}
		if !strings.EqualFold(string(r[i:i+3]), "and") {
			continue
		}
		if i+3 < len(r) && !unicode.IsSpace(r[i+3]) {
			continue
		}
		// Byte offsets for slicing the original string.
		start := len(string(r[:i]))
		end := len(string(r[:i+3]))
		// Absorb the surrounding whitespace and a trailing Oxford comma so the
		// party names come back clean.
		for start > 0 && (region[start-1] == ' ' || region[start-1] == ',') {
			start--
		}
		for end < len(region) && region[end] == ' ' {
			end++
		}
		out = append(out, andCut{start: start, end: end})
		i += 2
	}
	return out
}

// isWordBoundaryBefore reports whether position i starts a word.
func isWordBoundaryBefore(r []rune, i int) bool {
	if i == 0 {
		return true
	}
	p := r[i-1]
	return !unicode.IsLetter(p) && !unicode.IsDigit(p)
}

// finalise cleans the extracted party names and applies the ordering and
// project-name rules.
func finalise(a *Agreement) {
	a.TDU = cleanParty(a.TDU)
	a.Generator = cleanParty(a.Generator)

	// A trailing "(Project Name)" or " - Project Name" on the generator names
	// the project, not the company. Only a trailing group is taken: the live
	// data also carries a mid-string "(CPS Energy)" that is part of the
	// utility's legal description and must survive.
	if a.Generator != "" {
		if m := reTrailingParen.FindStringSubmatch(a.Generator); m != nil {
			if name := strings.TrimSpace(m[1]); name != "" && !isCorporateSuffix(name) {
				a.ProjectName = name
				a.Generator = cleanParty(reTrailingParen.ReplaceAllString(a.Generator, ""))
			}
		}
		if a.ProjectName == "" {
			if m := reTrailingDashName.FindStringSubmatch(a.Generator); m != nil {
				if name := strings.TrimSpace(m[1]); name != "" {
					a.ProjectName = name
					a.Generator = cleanParty(reTrailingDashName.ReplaceAllString(a.Generator, ""))
				}
			}
		}
	}

	// The source does not guarantee TDU-first order: "FIRST AMENDMENT TO THE
	// GENERATION INTERCONNECTION AGREEMENT BETWEEN FPL ENERGY UPTON WIND IV,
	// L.P. AND LCRA TRANSMISSION SERVICES CORP" lists the generator first.
	if a.Generator != "" && IsTDU(a.Generator) && !IsTDU(a.TDU) {
		a.TDU, a.Generator = a.Generator, a.TDU
		a.Swapped = true
	}
	if a.Confidence == "" {
		a.Confidence = ConfidenceLow
	}
}

// isCorporateSuffix reports whether a trailing parenthetical is really part of
// the company name rather than a project label.
func isCorporateSuffix(s string) bool {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "LLC", "L.L.C.", "INC", "INC.", "LP", "L.P.", "LTD", "LTD.", "SGIA", "IA":
		return true
	}
	return false
}

// cleanParty trims the punctuation and articles that survive an extraction.
//
// A trailing period is deliberately preserved: it is part of the name far more
// often than it is stray punctuation ("AEP Texas Inc.", "Sharyland Utilities,
// L.P."), and truncating it would produce two spellings of one company.
func cleanParty(s string) string {
	s = field.Norm(s)
	s = strings.Trim(s, " ,;:-")
	for _, article := range []string{"the ", "The ", "THE "} {
		if strings.HasPrefix(s, article) {
			s = s[len(article):]
			break
		}
	}
	return strings.TrimSpace(s)
}
