package ercot

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// POI is a parsed "POI Location" cell: where a project connects to the grid.
//
// ERCOT publishes no coordinates anywhere in this report, so POI Location plus
// County is the only geographic handle the dataset has. The strings are free
// text written by many different people over eight years and carry at least
// four shapes:
//
//	"59903 Bearkat 345kV"                            bus, name, voltage
//	"#60404 Solstice Substation 345 kV"              hash-prefixed bus
//	"To the 138 kV Valley View Substation"           prose, voltage first
//	"tap 345kV 3109 Stryker - 3123 Trinidad"         a tap between two buses
//
// plus bracketed buses ("EDITHCLA7B [60505]"), parenthesised buses
// ("Tynan Substation (#8107)"), explicit labels ("Bus Number: 38830"),
// embedded newlines, and trailing prose describing the site.
//
// [Raw] is always preserved. Every structured field is best effort: this parser
// never fails and never discards, because a wrong guess about a substation name
// is recoverable from Raw and a dropped cell is not.
type POI struct {
	// Raw is the cell exactly as published, newlines and all.
	Raw string `json:"raw"`
	// Normalized is Raw flattened to one line with runs of whitespace
	// collapsed. It is what the other fields were derived from.
	Normalized string `json:"normalized,omitempty"`
	// KV is the interconnection voltage in kilovolts, 0 when none was stated.
	KV float64 `json:"kv,omitempty"`
	// IsTap reports a connection tapped into an existing line between two
	// buses rather than into a substation.
	IsTap bool `json:"is_tap"`
	// Substation is the best-effort primary station name. Empty for a tap,
	// where Endpoints carries the two ends instead.
	Substation string `json:"substation,omitempty"`
	// BusNumbers are the ERCOT bus numbers mentioned, in order of appearance
	// and deduplicated.
	BusNumbers []int `json:"bus_numbers,omitempty"`
	// Endpoints are the two ends of a tap, when they could be separated.
	Endpoints []POIEndpoint `json:"endpoints,omitempty"`
	// Notes holds any trailing lines beyond the first — developers sometimes
	// paste a paragraph describing the site into this cell.
	Notes string `json:"notes,omitempty"`
	// Parsed reports whether anything structured was recovered. False means
	// only Raw is meaningful.
	Parsed bool `json:"parsed"`
}

var (
	// kvRE matches a voltage with or without a space before the unit, and
	// tolerates "KV", "kv" and "k V".
	kvRE = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*k\s*v\b`)
	// circuitRE matches a circuit designator, whose number is not a bus.
	circuitRE = regexp.MustCompile(`(?i)\b(?:ckt|circuit|cir)\.?\s*#?\s*\d+`)
	// decimalRE matches a decimal number, e.g. the "345.00" ERCOT writes for a
	// bus voltage in PSS/E exports.
	decimalRE = regexp.MustCompile(`\d+\.\d+`)
	// busNumRE matches a standalone integer of plausible bus width. ERCOT bus
	// numbers observed run from 67 to 161257.
	busNumRE = regexp.MustCompile(`\b\d{2,7}\b`)
	// tapPrefixRE matches the leading tap marker and the connective noise after
	// it ("Tap on", "TAP LINE FROM", "Tap to").
	tapPrefixRE = regexp.MustCompile(`(?i)^\s*(?:to\s+)?tap\b(?:\s+(?:on|to|into|at|line|from|the))*\s*`)
	// leadingProseRE strips the prose openings that precede a substation name.
	leadingProseRE = regexp.MustCompile(`(?i)^\s*(?:to|at|in|into|near)\s+(?:the\s+)?`)
	// busLabelRE matches an explicitly labelled bus number.
	busLabelRE = regexp.MustCompile(`(?i)\bbus\s*(?:number|num|no|#)?\s*[:#]?\s*(\d{2,7})\b`)
	// busNameLabelRE matches an explicitly labelled bus name.
	busNameLabelRE = regexp.MustCompile(`(?i)\bbus\s*name\s*[:#]?\s*([^,;\n]+)`)
	// stationCodeRE matches the trailing "Station code: TORR" annotation.
	stationCodeRE = regexp.MustCompile(`(?i)\bstation\s*code\s*[:#]?\s*\S+`)
	// parenGroupRE matches a parenthetical or bracketed group.
	parenGroupRE = regexp.MustCompile(`[\(\[][^\)\]]*[\)\]]`)
	// endpointSplitRE splits the two ends of a tap. Both ASCII hyphens and the
	// en/em dashes ERCOT's authors paste from Word are handled, as is " to ".
	endpointSplitRE = regexp.MustCompile(`(?i)\s+(?:-{1,3}|\x{2013}|\x{2014}|to)\s+`)
	// busTokenRE matches a bus-number token, optionally hash-prefixed, for
	// removal from a name.
	busTokenRE = regexp.MustCompile(`#?\b\d{2,7}\b`)
	// wsRE collapses whitespace runs.
	wsRE = regexp.MustCompile(`\s+`)
	// trailingNoiseRE strips trailing words that qualify a line rather than
	// name a station. "Substation" is deliberately NOT stripped: it is part of
	// the published name ("Solstice Substation", "Valley View Substation").
	trailingNoiseRE = regexp.MustCompile(`(?i)[\s,\.;:\-]*\b(?:lines?|ckt|circuit)\s*$`)
)

// POIEndpoint is one end of a tapped line.
type POIEndpoint struct {
	// Name is the station name at this end, best effort.
	Name string `json:"name,omitempty"`
	// Bus is the ERCOT bus number at this end, 0 when absent.
	Bus int `json:"bus,omitempty"`
}

// ParsePOI parses a POI Location cell.
//
// It never returns an error. A cell it cannot make sense of yields a POI whose
// Raw is set and whose Parsed is false, which is strictly more information than
// dropping the row.
func ParsePOI(raw string) POI {
	p := POI{Raw: raw}
	if strings.TrimSpace(raw) == "" {
		return p
	}

	// Split off trailing lines before flattening: the first line is the
	// location, anything after it is commentary a developer pasted in.
	lines := splitLines(raw)
	head := ""
	var tail []string
	for _, ln := range lines {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		if head == "" {
			head = ln
			continue
		}
		tail = append(tail, strings.TrimSpace(ln))
	}
	p.Notes = strings.Join(tail, " ")
	p.Normalized = collapse(field.Norm(strings.Join(lines, " ")))
	if head == "" {
		return p
	}
	head = collapse(field.Norm(head))

	// Voltage. Read from the whole cell so a note carrying the only voltage
	// still contributes.
	if m := kvRE.FindStringSubmatch(head); m != nil {
		p.KV = mustFloat(m[1])
	} else if m := kvRE.FindStringSubmatch(p.Normalized); m != nil {
		p.KV = mustFloat(m[1])
	}

	// Bus numbers, from the masked text so voltages, circuit numbers and
	// decimals cannot be mistaken for buses.
	p.BusNumbers = extractBuses(p.Normalized)

	p.IsTap = tapPrefixRE.MatchString(head)
	if p.IsTap {
		p.Endpoints = parseEndpoints(head)
	} else {
		p.Substation = parseSubstation(head)
	}

	p.Parsed = p.KV > 0 || len(p.BusNumbers) > 0 || p.Substation != "" || len(p.Endpoints) > 0
	return p
}

// splitLines splits on any newline convention without allocating a regexp.
func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Split(s, "\n")
}

// collapse reduces whitespace runs to single spaces and trims.
func collapse(s string) string { return strings.TrimSpace(wsRE.ReplaceAllString(s, " ")) }

func mustFloat(s string) float64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return f
}

// maskNonBusNumbers blanks the numbers that are not bus numbers, so a plain
// integer scan over the result is safe.
func maskNonBusNumbers(s string) string {
	s = kvRE.ReplaceAllString(s, " ")
	s = circuitRE.ReplaceAllString(s, " ")
	s = decimalRE.ReplaceAllString(s, " ")
	return s
}

// extractBuses returns the bus numbers in order of appearance, deduplicated.
//
// An explicitly labelled bus ("Bus Number: 38830", "(Bus# 178)") is taken
// first, because a labelled number is unambiguous and should lead the list.
func extractBuses(s string) []int {
	masked := maskNonBusNumbers(s)
	seen := make(map[int]struct{}, 4)
	var out []int
	add := func(v string) {
		n, err := strconv.Atoi(v)
		if err != nil || n < 10 {
			return
		}
		if _, dup := seen[n]; dup {
			return
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	for _, m := range busLabelRE.FindAllStringSubmatch(masked, -1) {
		add(m[1])
	}
	for _, m := range busNumRE.FindAllString(masked, -1) {
		add(m)
	}
	return out
}

// parseSubstation recovers the station name from a non-tap location.
func parseSubstation(head string) string {
	// An explicit "Bus Name: X" label wins outright.
	if m := busNameLabelRE.FindStringSubmatch(head); m != nil {
		if n := cleanName(m[1]); n != "" {
			return n
		}
	}
	s := leadingProseRE.ReplaceAllString(head, "")
	s = stationCodeRE.ReplaceAllString(s, " ")
	s = parenGroupRE.ReplaceAllString(s, " ")
	s = kvRE.ReplaceAllString(s, " ")
	s = circuitRE.ReplaceAllString(s, " ")
	s = decimalRE.ReplaceAllString(s, " ")
	// Remove standalone bus numbers wherever they sit; "#" may prefix them.
	s = busTokenRE.ReplaceAllString(s, " ")
	return cleanName(s)
}

// parseEndpoints splits a tap into its two ends.
func parseEndpoints(head string) []POIEndpoint {
	body := tapPrefixRE.ReplaceAllString(head, "")
	body = kvRE.ReplaceAllString(body, " ")
	body = circuitRE.ReplaceAllString(body, " ")
	body = decimalRE.ReplaceAllString(body, " ")
	body = collapse(body)
	if body == "" {
		return nil
	}
	parts := endpointSplitRE.Split(body, -1)
	if len(parts) < 2 {
		return nil
	}
	out := make([]POIEndpoint, 0, len(parts))
	for _, part := range parts {
		ep := POIEndpoint{}
		if buses := extractBuses(part); len(buses) > 0 {
			ep.Bus = buses[0]
		}
		ep.Name = cleanName(busTokenRE.ReplaceAllString(
			parenGroupRE.ReplaceAllString(part, " "), " "))
		if ep.Bus == 0 && ep.Name == "" {
			continue
		}
		out = append(out, ep)
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// cleanName trims the punctuation and filler left behind by the maskers.
func cleanName(s string) string {
	s = collapse(s)
	s = trailingNoiseRE.ReplaceAllString(s, "")
	s = strings.Trim(s, " \t,;:.-_#()[]")
	s = collapse(s)
	// A name that is only punctuation or a single character is noise.
	if len(s) < 2 {
		return ""
	}
	return s
}
