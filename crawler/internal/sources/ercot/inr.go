package ercot

import (
	"regexp"
	"strings"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// inrRE matches an ERCOT interconnection request number: a two-digit year, the
// literal INR, a sequence number, and an optional lower-case letter marking a
// project split ("15INR0064b", "13INR0010a").
//
// The pre-2019 workbooks use the same shape even though the system was then
// called GINR.
var inrRE = regexp.MustCompile(`^\d{2}INR\d{3,6}[A-Za-z]?$`)

// NormalizeINR trims and upper-cases the INR body while preserving the split
// suffix's case, returning the canonical form used as a natural key.
//
// Returns ok=false for anything that is not an INR. That check is load-bearing:
// ERCOT places footnote paragraphs directly beneath several tables, in the same
// column as the INR ("* Includes only those projects cancelled after the
// developer makes a Full Interconnection Study (FIS) request."). Without a
// shape check those rows become records with a 400-character primary key.
func NormalizeINR(s string) (string, bool) {
	v := field.Norm(s)
	if v == "" || len(v) > 16 {
		return "", false
	}
	// Upper-case everything but keep the trailing split letter as published,
	// since "0064b" and "0064B" are the same project and the report is
	// consistent about lower case.
	upper := strings.ToUpper(v)
	if !inrRE.MatchString(upper) {
		return "", false
	}
	return upper, true
}

// IsINR reports whether s is a well-formed interconnection request number.
func IsINR(s string) bool {
	_, ok := NormalizeINR(s)
	return ok
}

// splitSuffix returns the project-split letter of an INR, or "".
//
// A developer may split one physical project into several INRs during the
// interconnection process. Because of a RIOO interface limitation the children
// do not inherit the original's milestone dates, so a split project shows a
// suspiciously blank history without being new. The suffix is the only in-band
// evidence of that, and it is surfaced on the payload rather than used to merge
// rows: merging would invent a lineage ERCOT does not publish.
func splitSuffix(inr string) string {
	if inr == "" {
		return ""
	}
	last := inr[len(inr)-1]
	if last >= 'A' && last <= 'Z' || last >= 'a' && last <= 'z' {
		return strings.ToLower(string(last))
	}
	return ""
}

// baseINR returns the INR without its project-split suffix, which is the
// closest thing ERCOT publishes to a stable identifier for the original
// project. It is emitted alongside the INR, never substituted for it.
func baseINR(inr string) string {
	if s := splitSuffix(inr); s != "" {
		return inr[:len(inr)-1]
	}
	return inr
}
