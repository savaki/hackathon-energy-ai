// Package field converts the raw text found in government spreadsheets, CSV
// exports and HTML tables into Go values.
//
// It exists because the same handful of quirks recur across every source in
// scope, and re-deriving them per parser is how bugs like the "1-1-1900"
// null-date poisoning date arithmetic get shipped:
//
//   - Dates arrive in at least eight formats, sometimes as an Excel serial
//     number, and a missing date is frequently written as 1-1-1900 rather than
//     left blank. See [IsNullDate] and [Date].
//   - Numbers arrive with currency symbols, thousands separators, percent
//     signs and accounting-style parenthesised negatives.
//   - Zero and negative capacities are legitimate — they encode the net change
//     for a repowering project — so they must never be treated as "missing".
//   - Header and cell text carries non-breaking spaces and embedded newlines
//     from merged Excel cells.
//
// Every conversion returns a typed [*ConvError] on failure so callers can
// distinguish "this cell is garbage" from "this cell is empty".
//
// Usage:
//
//	cod, err := field.Date(row["Projected COD"])
//	if err != nil {
//	        return fmt.Errorf("project %s: %w", inr, err)
//	}
//	if cod.IsZero() {
//	        // no commercial operation date published yet — not year 1900
//	}
//
//	mw, err := field.Float(row["Capacity (MW)"]) // may legitimately be <= 0
package field

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Kind names the conversion that failed. It is part of [ConvError] so callers
// can branch on the category without string matching.
type Kind string

// Conversion kinds reported by [ConvError].
const (
	KindDate  Kind = "date"
	KindFloat Kind = "float"
	KindInt   Kind = "int"
	KindBool  Kind = "bool"
)

// ErrUnparseable is the sentinel wrapped by every [ConvError]. Use
// errors.Is(err, field.ErrUnparseable) to detect any conversion failure.
var ErrUnparseable = errors.New("field: unparseable value")

// ConvError reports a value that could not be converted. The offending input is
// retained (truncated) so log lines identify the bad cell without a second
// lookup into the source file.
type ConvError struct {
	// Kind is the conversion that was attempted.
	Kind Kind
	// Input is the normalised text that failed, truncated to 64 runes.
	Input string
}

// Error implements the error interface.
func (e *ConvError) Error() string {
	return fmt.Sprintf("field: cannot parse %q as %s", e.Input, e.Kind)
}

// Unwrap returns [ErrUnparseable] so errors.Is matches any conversion failure.
func (e *ConvError) Unwrap() error { return ErrUnparseable }

func convErr(k Kind, in string) *ConvError {
	const maxLen = 64
	r := []rune(in)
	if len(r) > maxLen {
		in = string(r[:maxLen]) + "…"
	}
	return &ConvError{Kind: k, Input: in}
}

// NullDateSentinel is the literal value ERCOT (and several other publishers)
// writes where a date is unknown. Parsing it as a real date silently poisons
// every "days until" and "age of filing" calculation downstream, which is why
// [Date] maps it — and anything else that resolves to 1900-01-01 — to the zero
// time.
const NullDateSentinel = "1-1-1900"

// nullTokens are non-date strings that mean "no value". Compared after [Key]
// normalisation, so case and spacing do not matter.
var nullTokens = map[string]struct{}{
	"":               {},
	"n/a":            {},
	"na":             {},
	"n.a.":           {},
	"none":           {},
	"null":           {},
	"nil":            {},
	"-":              {},
	"--":             {},
	"---":            {},
	"tbd":            {},
	"tba":            {},
	"unknown":        {},
	"unspecified":    {},
	"not applicable": {},
	"0000-00-00":     {},
	"00/00/0000":     {},
}

// IsNull reports whether s is one of the strings these datasets use to mean
// "no value" — empty, "N/A", "TBD", a lone dash and similar. Comparison is
// case- and whitespace-insensitive.
func IsNull(s string) bool {
	return isNullKey(Key(s))
}

// isNullKey is IsNull for a string that is already [Key]-normalised. The
// exported conversions all normalise their input once on entry; routing them
// through IsNull would run the rune-by-rune Norm pass and a ToLower allocation
// a second time on every cell of every row.
func isNullKey(k string) bool {
	_, ok := nullTokens[k]
	return ok
}

// IsNullDate reports whether s denotes a missing date rather than a real one.
//
// It is true for the empty string, for the null tokens accepted by [IsNull],
// and for anything that resolves to 1900-01-01 or earlier — the
// [NullDateSentinel] "1-1-1900" and its many spellings ("1/1/1900",
// "01-01-1900", "1900-01-01", "1-1-1900 0:00", Excel serials 0 and 1).
//
// The cut-off is a range, not that one day, deliberately: the whole of 1899 and
// earlier is unreachable in an Excel 1900-system serial and meaningless in
// energy-infrastructure filings, so any date down there is a placeholder rather
// than a fact. Nothing in scope has a real pre-1901 date.
func IsNullDate(s string) bool {
	if IsNull(s) {
		return true
	}
	t, _, err := parseAny(Norm(s))
	if err != nil {
		return false
	}
	return isNullTime(t)
}

// isNullTime reports whether t is the zero time or falls on or before the end
// of 1900-01-01, which every source in scope uses as its "no date" placeholder.
func isNullTime(t time.Time) bool {
	if t.IsZero() {
		return true
	}
	return !t.After(time.Date(1900, time.January, 1, 23, 59, 59, 0, time.UTC))
}

// Date converts s to a time.Time in UTC.
//
// A missing date — empty, "N/A", or the [NullDateSentinel] "1-1-1900" — returns
// the zero time.Time and a nil error. Callers test with t.IsZero(); they must
// not test for the year 1900, and must not feed the result into date arithmetic
// without that check.
//
// Recognised formats include US m/d/y and m-d-y (2- or 4-digit year), ISO
// y-m-d, month-name forms ("Jan 2, 2006", "2-Jan-2006"), any of those with a
// 24-hour or AM/PM time attached, RFC3339, and bare Excel serial numbers.
func Date(s string) (time.Time, error) {
	return DateIn(s, time.UTC)
}

// DateIn is [Date] with an explicit location for values that carry no zone.
// Use it when a source publishes wall-clock local times (ERCOT is Central) and
// the exact instant matters; prefer [Date] otherwise so records compare
// consistently.
func DateIn(s string, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	n := Norm(s)
	if isNullKey(strings.ToLower(n)) {
		return time.Time{}, nil
	}
	t, hasZone, err := parseAny(n)
	if err != nil {
		return time.Time{}, convErr(KindDate, n)
	}
	if isNullTime(t) {
		return time.Time{}, nil
	}
	if hasZone {
		// The input carried its own offset (RFC3339 "…-05:00"). That is
		// authoritative, so normalise to UTC and ignore loc — otherwise the
		// returned Location is a fixed offset zone, encoding/json serialises it
		// with that offset, and the same instant hashes two different ways.
		return t.UTC(), nil
	}
	// Zone-less layouts are parsed as UTC wall clock; re-stamp in loc.
	if loc != time.UTC {
		t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), loc)
	}
	return t, nil
}

// dateLayouts is ordered most-specific first: a layout with a time component
// must be tried before its date-only prefix, or "1/2/2006 15:04" would parse as
// "1/2/2006" with trailing junk rejected.
var dateLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02",
	"2006/01/02",
	"1/2/2006 3:04:05 PM",
	"1/2/2006 3:04 PM",
	"1/2/2006 15:04:05",
	"1/2/2006 15:04",
	"1/2/2006",
	"1-2-2006 3:04:05 PM",
	"1-2-2006 3:04 PM",
	"1-2-2006 15:04:05",
	"1-2-2006 15:04",
	"1-2-2006",
	"1/2/06 15:04",
	"1/2/06",
	"1-2-06",
	"2-Jan-2006",
	"2-Jan-06",
	"2 Jan 2006",
	"Jan 2, 2006",
	"January 2, 2006",
	"Jan 2 2006",
	"January 2 2006",
	"20060102",
}

// parseAny tries every recognised layout. hasZone reports that the input
// carried an explicit UTC offset, which the caller must respect rather than
// reinterpreting the wall clock in another location.
func parseAny(n string) (t time.Time, hasZone bool, err error) {
	if n == "" {
		return time.Time{}, false, convErr(KindDate, n)
	}
	for _, layout := range dateLayouts {
		if t, err := time.ParseInLocation(layout, n, time.UTC); err == nil {
			return t, t.Location() != time.UTC, nil
		}
	}
	// Excel writes dates as a serial day count when the cell has no number
	// format. Only accept a plausible calendar range so that a bare "2024" in a
	// "Year" column is rejected rather than silently becoming 1905-06-16.
	if f, err := strconv.ParseFloat(n, 64); err == nil {
		switch {
		case f >= 0 && f <= 1:
			// Serial 0 and 1 are the "no date" placeholder; let the caller's
			// null check collapse them.
			return ExcelSerialToTime(f), false, nil
		case f >= minExcelSerial && f <= maxExcelSerial:
			return ExcelSerialToTime(f), false, nil
		}
	}
	return time.Time{}, false, convErr(KindDate, n)
}

const (
	// minExcelSerial is 1910-01-01. Anything smaller (but above the null
	// placeholder) is far likelier to be a bare year or a count that happens to
	// sit in a date column than a real date, so it is rejected rather than
	// silently becoming 1905.
	minExcelSerial = 3654
	// maxExcelSerial is 9999-12-31, the largest date Excel represents.
	maxExcelSerial = 2958465
)

// ExcelSerialToTime converts an Excel 1900-system serial day number to a UTC
// time.
//
// It reproduces Excel's deliberate 1900 leap-year bug: Excel believes
// 1900-02-29 existed, so serials below 61 are offset from 1899-12-31 and
// everything from 61 up from 1899-12-30. Consequence worth knowing: serial 60
// is Excel's phantom 1900-02-29, which has no real calendar date, and this
// function maps it to 1900-03-01 — the same day as serial 61. That collision is
// unavoidable and harmless here, because [Date] treats the whole of 1900 and
// earlier as a null placeholder anyway.
//
// Serials 0 and 1 land on or before 1900-01-01 and are therefore null to
// [Date].
func ExcelSerialToTime(serial float64) time.Time {
	base := time.Date(1899, time.December, 30, 0, 0, 0, 0, time.UTC)
	if serial < 61 {
		base = time.Date(1899, time.December, 31, 0, 0, 0, 0, time.UTC)
	}
	days := int(serial)
	frac := serial - float64(days)
	// Round to the nearest second: Excel fractions are binary approximations and
	// 0.5 of a day must come out as exactly 12:00:00, not 11:59:59.999.
	secs := int(frac*86400 + 0.5)
	return base.AddDate(0, 0, days).Add(time.Duration(secs) * time.Second)
}

// Float converts s to a float64, tolerating the decoration these publishers add
// to numeric cells: currency symbols, thousands separators, a trailing percent
// sign, a trailing unit ("MW", "kV"), and accounting negatives written as
// "(1,234.5)".
//
// An empty or null cell returns 0 with a nil error. Zero and negative results
// are returned as-is: in interconnection queues a negative capacity is real
// data — it encodes the net change for a repowering project — so callers must
// not treat "<= 0" as "missing".
func Float(s string) (float64, error) {
	n := Norm(s)
	if isNullKey(strings.ToLower(n)) {
		return 0, nil
	}
	cleaned, negate := cleanNumeric(n)
	if cleaned == "" {
		return 0, convErr(KindFloat, n)
	}
	f, err := strconv.ParseFloat(cleaned, 64)
	if err != nil {
		return 0, convErr(KindFloat, n)
	}
	if negate {
		f = -f
	}
	return f, nil
}

// Int converts s to an int64 using the same tolerance as [Float]. A value with
// a fractional part is rejected rather than truncated, because silently
// dropping ".5" from a capacity is worse than an error.
func Int(s string) (int64, error) {
	n := Norm(s)
	if isNullKey(strings.ToLower(n)) {
		return 0, nil
	}
	cleaned, negate := cleanNumeric(n)
	if cleaned == "" {
		return 0, convErr(KindInt, n)
	}
	if i, err := strconv.ParseInt(cleaned, 10, 64); err == nil {
		if negate {
			i = -i
		}
		return i, nil
	}
	// Spreadsheets store integers as floats ("42.0"); accept those but refuse
	// to truncate a genuine fraction.
	f, err := strconv.ParseFloat(cleaned, 64)
	if err != nil || f != float64(int64(f)) {
		return 0, convErr(KindInt, n)
	}
	i := int64(f)
	if negate {
		i = -i
	}
	return i, nil
}

// cleanNumeric strips decoration from a numeric string and reports whether an
// accounting-style parenthesised negative was seen.
func cleanNumeric(n string) (cleaned string, negate bool) {
	if len(n) > 1 && strings.HasPrefix(n, "(") && strings.HasSuffix(n, ")") {
		negate = true
		n = n[1 : len(n)-1]
	}
	var b strings.Builder
	b.Grow(len(n))
	for _, r := range n {
		switch {
		case r >= '0' && r <= '9', r == '.', r == '+':
			b.WriteRune(r)
		case r == '-' || r == '−': // ASCII hyphen or Unicode minus
			b.WriteRune('-')
		case r == 'e' || r == 'E':
			// Only meaningful as an exponent; a stray "E" in a unit suffix is
			// dropped by the default branch below because it has no digits
			// after it, which ParseFloat then rejects.
			b.WriteRune(r)
		default:
			// Drop $ , % whitespace and unit suffixes.
		}
	}
	// A trailing exponent marker can only be the tail of a dropped unit suffix
	// ("5 MWe"), never a real exponent, so remove it.
	return strings.TrimRight(b.String(), "eE"), negate
}

// boolTrue and boolFalse hold the spellings seen in these datasets. Compared
// after [Key] normalisation.
var (
	boolTrue  = map[string]struct{}{"true": {}, "t": {}, "yes": {}, "y": {}, "1": {}, "x": {}, "on": {}, "checked": {}}
	boolFalse = map[string]struct{}{"false": {}, "f": {}, "no": {}, "n": {}, "0": {}, "off": {}, "unchecked": {}}
)

// Bool converts s to a bool, accepting yes/no, y/n, true/false, 1/0, on/off and
// a bare "X" (used as a checkmark in spreadsheet columns). An empty or null
// cell returns false with a nil error.
func Bool(s string) (bool, error) {
	k := Key(s)
	if isNullKey(k) {
		return false, nil
	}
	if _, ok := boolTrue[k]; ok {
		return true, nil
	}
	if _, ok := boolFalse[k]; ok {
		return false, nil
	}
	return false, convErr(KindBool, Norm(s))
}

// Norm normalises text for storage and comparison: it converts non-breaking
// spaces (rife in HTML tables and in Excel cells copied from the web) and all
// other Unicode space, including embedded newlines from merged header cells,
// to ordinary spaces, collapses runs of whitespace to one, strips zero-width
// and BOM characters, and trims the ends.
//
// It is deliberately not a lossy "slug" function — case and punctuation are
// preserved so that a normalised header still reads as the publisher wrote it.
func Norm(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := true // leading whitespace is dropped
	for _, r := range s {
		switch {
		case r == '\uFEFF' || r == '\u200B' || r == '\u200C' || r == '\u200D':
			// Zero-width and BOM: drop entirely, they are invisible padding.
			continue
		case unicode.IsSpace(r) || r == '\u00A0' || r == '\u2007' || r == '\u202F':
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
		default:
			b.WriteRune(r)
			prevSpace = false
		}
	}
	return strings.TrimRight(b.String(), " ")
}

// Key returns a lookup key for s: [Norm] plus lowercasing. Use it to match
// column names when the publisher's capitalisation is not stable between
// releases — "Capacity (MW)" and "CAPACITY (MW)" share a key.
func Key(s string) string {
	return strings.ToLower(Norm(s))
}

// Empty reports whether s is empty once normalised. Distinct from [IsNull],
// which also treats "N/A" and friends as absent.
func Empty(s string) bool { return Norm(s) == "" }
