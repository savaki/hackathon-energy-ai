package delimited

import (
	"strings"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// Speaker is one entry from a conference agenda's speakers column.
type Speaker struct {
	// Name is the person, e.g. "David Roop".
	Name string
	// Company is the affiliation in parentheses, e.g. "Mitsubishi Electric
	// Power Products, Inc." — including any commas it contains.
	Company string
}

// String renders the speaker back in the source format.
func (s Speaker) String() string {
	if s.Company == "" {
		return s.Name
	}
	return s.Name + "(" + s.Company + ")"
}

// ParseSpeakers splits a "speakers" column of the form
// "Name(Company), Name(Company)" into its entries.
//
// The trap this exists for: company names contain commas of their own. The
// real value
//
//	David Roop(Mitsubishi Electric Power Products, Inc.), Jane Doe(ACME)
//
// has two speakers, not three. Splitting on "," yields
// "David Roop(Mitsubishi Electric Power Products", " Inc.)" and " Jane
// Doe(ACME)" — a corrupted record that looks plausible enough to ship. So the
// split is on the ")"-then-comma boundary: a comma only separates entries when
// it is outside parentheses.
//
// Real-world sloppiness that is tolerated rather than rejected:
//
//   - An entry with no parentheses at all is a name with no company.
//   - Nested parentheses, e.g. "A(B (C), Inc.)", stay with the company.
//   - An unbalanced "(" runs to the end of the string, because the alternative
//     is discarding the affiliation entirely.
//   - Empty entries from a trailing or doubled comma are dropped.
//   - Semicolons are accepted as a separator alongside commas, because some
//     sites use them.
//
// Returns nil for empty input.
func ParseSpeakers(s string) []Speaker {
	s = field.Norm(s)
	if s == "" {
		return nil
	}
	var out []Speaker
	for _, chunk := range splitOutsideParens(s) {
		sp, ok := parseSpeaker(chunk)
		if ok {
			out = append(out, sp)
		}
	}
	return out
}

// splitOutsideParens splits on commas and semicolons that are not inside
// parentheses. Depth is clamped at zero so a stray ")" cannot make it negative
// and start splitting inside a later legitimate group.
func splitOutsideParens(s string) []string {
	var (
		out   []string
		start int
		depth int
	)
	for i, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',', ';':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

// parseSpeaker splits one entry into name and company. ok is false for an entry
// that is blank once trimmed.
func parseSpeaker(chunk string) (Speaker, bool) {
	chunk = strings.TrimSpace(chunk)
	if chunk == "" {
		return Speaker{}, false
	}
	open := strings.Index(chunk, "(")
	if open < 0 {
		return Speaker{Name: chunk}, true
	}
	name := strings.TrimSpace(chunk[:open])
	company := chunk[open+1:]
	// Drop the matching close paren if the entry is balanced; an unbalanced
	// entry keeps everything after "(" rather than losing the affiliation.
	if strings.HasSuffix(company, ")") {
		company = company[:len(company)-1]
	}
	company = strings.TrimSpace(company)
	if name == "" && company == "" {
		return Speaker{}, false
	}
	return Speaker{Name: name, Company: company}, true
}

// SpeakerNames returns just the names, in order. Convenience for building a
// natural key without discarding the affiliations first.
func SpeakerNames(speakers []Speaker) []string {
	out := make([]string, 0, len(speakers))
	for _, s := range speakers {
		out = append(out, s.Name)
	}
	return out
}
