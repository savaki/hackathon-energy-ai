package ercot

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MORAEdition is one published MORA workbook as advertised on the Resource
// Adequacy page.
type MORAEdition struct {
	// Period is the OUTLOOK month — the month the report assesses — taken from
	// the filename (MORA_October2026.xlsx -> 2026-10). It is the ordering key:
	// the publish date runs about two months earlier and would order the same
	// way today, but the outlook month is the report's identity in ERCOT's own
	// naming and survives a late or revised publication.
	Period Period
	// PublishDate is the date ERCOT posted the files, taken from the
	// /files/docs/{yyyy}/{mm}/{dd}/ URL path. Midnight in [ercotZone], because
	// only the publisher's calendar date is known and the object-key layout
	// embeds exactly that date.
	PublishDate time.Time
	// XLSXURL is the data artifact this crawler fetches.
	XLSXURL string
	// PDFURL is the companion narrative document. It is recorded as provenance
	// on every record and never fetched: the workbook carries the data, and
	// the PDF duplicates it in prose.
	PDFURL string
}

// ErrNoMORAEditions is returned when the discovery page parses but contains no
// MORA workbook link. The page always lists the current editions, so an empty
// result means ERCOT restructured the page — an error, not an empty crawl,
// because silently succeeding would look identical to the source having been
// switched off.
var ErrNoMORAEditions = errors.New("ercot: discovery page contained no MORA editions")

// moraHrefRE finds MORA artifact links in the discovery page.
//
// Case-insensitive because the live page is not consistent: 21 of the 22
// editions listed on 2026-08-08 use "MORA_February2026" casing but February
// 2025 is published as "mora_february2025.xlsx". Both absolute URLs
// (https://www.ercot.com/files/docs/...) and host-relative ones
// (/files/docs/...) are accepted, though the live page currently uses only
// absolute ones.
var moraHrefRE = regexp.MustCompile(
	`(?i)href="((?:https?://[^"/]+)?/files/docs/(\d{4})/(\d{2})/(\d{2})/(mora_[a-z]+_?\d{4})\.(xlsx|pdf))"`)

// moraDocPathRE extracts the publish date from a /files/docs/ URL path.
var moraDocPathRE = regexp.MustCompile(`(?i)^/files/docs/(\d{4})/(\d{2})/(\d{2})/`)

// moraFilenameRE splits a MORA filename stem into month name and year. The
// optional underscore tolerates a "MORA_October_2026" variant even though
// every live filename runs the month and year together.
var moraFilenameRE = regexp.MustCompile(`(?i)^mora_([a-z]+?)_?(\d{4})$`)

// ParseMORAFilename extracts the outlook month from a MORA filename or
// filename stem, e.g. "MORA_October2026.xlsx" -> 2026-10. ok is false for
// anything that is not a MORA filename.
func ParseMORAFilename(name string) (Period, bool) {
	stem := strings.TrimSpace(name)
	if i := strings.LastIndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	m := moraFilenameRE.FindStringSubmatch(stem)
	if m == nil {
		return Period{}, false
	}
	monthWord := strings.ToLower(m[1])
	if len(monthWord) < 3 {
		return Period{}, false
	}
	month, ok := monthByAbbrev[monthWord[:3]]
	if !ok {
		return Period{}, false
	}
	// The abbreviation map accepts any word starting with a valid three-letter
	// prefix; require the full month name so "MORA_Junk2026" is rejected.
	if !strings.EqualFold(monthWord, strings.ToLower(month.String())) {
		return Period{}, false
	}
	year, err := strconv.Atoi(m[2])
	if err != nil || year < 2020 || year > 2200 {
		return Period{}, false
	}
	return Period{Year: year, Month: month}, true
}

// ParseMORADiscovery extracts MORA editions from the Resource Adequacy page.
//
// A regex over hrefs, not an HTML tree walk, is deliberate: the page is a
// server-rendered document list whose only stable, load-bearing feature is the
// /files/docs/{date}/MORA_{month}{year}.{ext} link shape, and a tree walk would
// couple this parser to Bootstrap markup that ERCOT can reshuffle freely.
//
// baseURL resolves host-relative links. Duplicate links are collapsed (the
// live page lists the November 2025 PDF twice), .pdf links are attached to
// their .xlsx sibling as [MORAEdition.PDFURL], and a month listed only as a
// PDF is dropped — there is no data artifact to fetch. The result is sorted
// oldest first by (Period, PublishDate).
func ParseMORADiscovery(body []byte, baseURL string) ([]MORAEdition, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("ercot: MORA discovery base URL %q: %w", baseURL, err)
	}

	// Keyed by (period, publish date) so a revised edition posted on a
	// different day stays distinct from the original publication.
	type editionKey struct {
		period Period
		pub    string
	}
	byKey := map[editionKey]*MORAEdition{}
	var order []editionKey

	for _, m := range moraHrefRE.FindAllStringSubmatch(string(body), -1) {
		href, ext := m[1], strings.ToLower(m[6])
		period, ok := ParseMORAFilename(m[5])
		if !ok {
			continue
		}
		ref, err := url.Parse(href)
		if err != nil {
			continue
		}
		abs := base.ResolveReference(ref).String()
		pub, ok := publishDateFromURL(abs)
		if !ok {
			continue
		}
		k := editionKey{period: period, pub: pub.Format("2006-01-02")}
		e := byKey[k]
		if e == nil {
			e = &MORAEdition{Period: period, PublishDate: pub}
			byKey[k] = e
			order = append(order, k)
		}
		switch ext {
		case "xlsx":
			e.XLSXURL = abs
		case "pdf":
			e.PDFURL = abs
		}
	}

	out := make([]MORAEdition, 0, len(order))
	for _, k := range order {
		e := byKey[k]
		if e.XLSXURL == "" {
			// PDF-only listing: nothing to fetch. Not an error — the PDF is a
			// narrative document and the month may gain its workbook later.
			continue
		}
		out = append(out, *e)
	}
	if len(out) == 0 {
		return nil, ErrNoMORAEditions
	}
	SortMORAEditions(out)
	return out, nil
}

// SortMORAEditions orders editions oldest first by outlook month, then publish
// date, then URL, making the order total and stable across runs.
func SortMORAEditions(eds []MORAEdition) {
	slices.SortFunc(eds, func(a, b MORAEdition) int {
		if c := a.Period.Compare(b.Period); c != 0 {
			return c
		}
		if c := a.PublishDate.Compare(b.PublishDate); c != 0 {
			return c
		}
		return strings.Compare(a.XLSXURL, b.XLSXURL)
	})
}

// CurrentMORA reduces editions to one per outlook month: the latest
// publication of each, which is the revision where one exists. ERCOT's own
// cover text says revised editions may be posted mid-month after material data
// errors, so two publish dates for one outlook month is an expected shape.
// The input must be sorted; [ParseMORADiscovery] returns it sorted.
func CurrentMORA(eds []MORAEdition) []MORAEdition {
	byPeriod := make(map[Period]MORAEdition, len(eds))
	for _, e := range eds {
		prev, seen := byPeriod[e.Period]
		if !seen || e.PublishDate.After(prev.PublishDate) {
			byPeriod[e.Period] = e
		}
	}
	out := make([]MORAEdition, 0, len(byPeriod))
	for _, e := range byPeriod {
		out = append(out, e)
	}
	SortMORAEditions(out)
	return out
}
