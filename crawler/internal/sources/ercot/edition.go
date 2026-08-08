package ercot

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Period is a report's calendar month — "the July 2026 edition" — independent
// of when ERCOT actually published it.
//
// Period, not PublishDate, is the ordering key for the archive. Every edition
// older than mid-2020 was uploaded in one backfill and shares the identical
// PublishDate 2020-06-29T15:45:17-05:00, so ordering by PublishDate puts
// December 2018, January 2019, July 2019 and April 2020 at the same instant in
// arbitrary map order. Diffing them in that order would emit nonsense.
type Period struct {
	// Year is the report's calendar year.
	Year int
	// Month is the report's calendar month.
	Month time.Month
}

// String renders the period as YYYY-MM.
func (p Period) String() string {
	if p.IsZero() {
		return ""
	}
	return fmt.Sprintf("%04d-%02d", p.Year, int(p.Month))
}

// IsZero reports whether the period is unset.
func (p Period) IsZero() bool { return p.Year == 0 || p.Month == 0 }

// Compare orders periods chronologically, returning -1, 0 or +1. It is the
// comparison [slices.SortFunc] wants.
func (p Period) Compare(q Period) int {
	if c := cmpInt(p.Year, q.Year); c != 0 {
		return c
	}
	return cmpInt(int(p.Month), int(q.Month))
}

// Before reports whether p precedes q.
func (p Period) Before(q Period) bool { return p.Compare(q) < 0 }

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// ParsePeriod parses a YYYY-MM string, the form [Period.String] produces.
func ParsePeriod(s string) (Period, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Period{}, nil
	}
	t, err := time.Parse("2006-01", s)
	if err != nil {
		return Period{}, fmt.Errorf("ercot: bad period %q: %w", s, err)
	}
	return Period{Year: t.Year(), Month: t.Month()}, nil
}

// Edition is one published GIS workbook.
type Edition struct {
	// DocID is ERCOT's document identifier and the only parameter the download
	// endpoint takes.
	DocID string
	// ConstructedName is the archive filename, e.g.
	// "RPT.00015933.0000000000000000.20260803.153950829.GIS_Report_July2026.xlsx".
	// It is preserved verbatim in the object key.
	ConstructedName string
	// FriendlyName is the human name, e.g. "GIS_Report_July2026". It is the
	// only place the report's own calendar month appears.
	FriendlyName string
	// PublishDate is ERCOT's publication timestamp, retaining the source's
	// -05:00 offset so the publisher's own local date survives formatting.
	PublishDate time.Time
	// Period is the report's calendar month, derived from FriendlyName.
	Period Period
	// Extension is the artifact type; every observed entry is "xlsx".
	Extension string
	// ContentSize is the advertised byte length. Advisory only: it is not
	// checked against the download, because ERCOT reports it as a string and a
	// mismatch is not by itself evidence of corruption.
	ContentSize int64
	// ReportTypeID is the archive's report type, "15933" for this feed.
	ReportTypeID string
	// SecurityStatus is "P" for public on every observed entry.
	SecurityStatus string
	// Revision is the correction marker parsed out of FriendlyName —
	// "CORRECTION", "CORRECTION2", "Corrected", "revised" — or empty for an
	// ordinary edition.
	Revision string
}

// IsRevision reports whether this edition is a correction or revision of an
// earlier publication of the same period.
func (e Edition) IsRevision() bool { return e.Revision != "" }

// docList mirrors the real response envelope. The endpoint does not return a
// bare array: docs/SOURCES.md lists only the inner Document fields, which is
// what a naive decoder trips over.
type docList struct {
	Res struct {
		DocumentList []struct {
			Document rawDoc `json:"Document"`
		} `json:"DocumentList"`
	} `json:"ListDocsByRptTypeRes"`
}

// rawDoc is one archive entry. Every field arrives as a JSON string, including
// the numeric-looking ones.
type rawDoc struct {
	DocID           string `json:"DocID"`
	ConstructedName string `json:"ConstructedName"`
	FriendlyName    string `json:"FriendlyName"`
	PublishDate     string `json:"PublishDate"`
	Extension       string `json:"Extension"`
	ContentSize     string `json:"ContentSize"`
	ReportTypeID    string `json:"ReportTypeID"`
	SecurityStatus  string `json:"SecurityStatus"`
}

// ErrNoEditions is returned when the archive listing decodes but contains no
// usable GIS edition. An empty archive is never correct for this feed, so it is
// an error rather than an empty result: silently succeeding would look
// identical to the source having been switched off.
var ErrNoEditions = errors.New("ercot: archive listing contained no GIS editions")

// gisFamilyPrefix selects the GIS report family.
//
// reportTypeId=15933 is not a single report. The live archive holds 168
// documents: 98 GIS_Report_* editions and 69
// Co-located_Battery_Identification_Report_* editions, which are a different
// report with a different schema. Fetching one as the other yields a workbook
// with no "Project Details" sheet.
const gisFamilyPrefix = "gis_report"

// periodRE extracts the calendar month from a FriendlyName. ERCOT is not
// consistent about the separator: both "GIS_Report_July2026" and
// "GIS_Report_April_2020" occur, as do the correction suffixes.
var periodRE = regexp.MustCompile(`(?i)^(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*[_\-\s]*(\d{4})(.*)$`)

var monthByAbbrev = map[string]time.Month{
	"jan": time.January, "feb": time.February, "mar": time.March,
	"apr": time.April, "may": time.May, "jun": time.June,
	"jul": time.July, "aug": time.August, "sep": time.September,
	"oct": time.October, "nov": time.November, "dec": time.December,
}

// parseFriendlyName splits a FriendlyName into its report family, calendar
// period and correction marker.
//
// It returns ok=false when the name is not a GIS edition, which is how the
// co-located battery reports sharing this report type are excluded.
func parseFriendlyName(friendly string) (period Period, revision string, ok bool) {
	norm := strings.TrimSpace(friendly)
	key := strings.ToLower(strings.ReplaceAll(norm, " ", "_"))
	if !strings.HasPrefix(key, gisFamilyPrefix) {
		return Period{}, "", false
	}
	rest := norm[len(gisFamilyPrefix):]
	rest = strings.TrimLeft(rest, "_- \t")

	m := periodRE.FindStringSubmatch(rest)
	if m == nil {
		return Period{}, "", false
	}
	month, found := monthByAbbrev[strings.ToLower(m[1][:3])]
	if !found {
		return Period{}, "", false
	}
	year, err := strconv.Atoi(m[2])
	if err != nil || year < 1990 || year > 2200 {
		return Period{}, "", false
	}
	revision = strings.Trim(m[3], "_- \t")
	return Period{Year: year, Month: month}, revision, true
}

// parsePublishDate parses ERCOT's timestamp, keeping the source offset.
//
// The offset is deliberately not normalised to UTC: the object key embeds the
// publication date, and ERCOT's own notion of "3 August" must not become
// "4 August" for a late-evening publication.
func parsePublishDate(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("ercot: empty PublishDate")
	}
	for _, layout := range []string{
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"01/02/2006 15:04:05",
		"01/02/2006",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("ercot: unparseable PublishDate %q", s)
}

// DecodeEditions parses an archive listing response into the GIS editions it
// contains, ordered oldest first by (Period, PublishDate).
//
// Entries that are not GIS editions, not public, or not .xlsx are dropped.
// Decoding never fails on an individual bad entry — a single malformed record
// must not cost the other 97 editions — but a listing yielding no editions at
// all returns [ErrNoEditions].
func DecodeEditions(body []byte) ([]Edition, error) {
	var dl docList
	if err := json.Unmarshal(body, &dl); err != nil {
		return nil, fmt.Errorf("ercot: decode archive listing: %w", err)
	}

	out := make([]Edition, 0, len(dl.Res.DocumentList))
	for _, entry := range dl.Res.DocumentList {
		d := entry.Document
		if d.DocID == "" {
			continue
		}
		// SecurityStatus "P" is public. An unknown status is treated as public
		// only when the field is absent, so a future "restricted" value cannot
		// be silently downloaded.
		if d.SecurityStatus != "" && !strings.EqualFold(d.SecurityStatus, "P") {
			continue
		}
		if d.Extension != "" && !strings.EqualFold(d.Extension, "xlsx") {
			continue
		}
		period, revision, ok := parseFriendlyName(d.FriendlyName)
		if !ok {
			continue
		}
		pub, err := parsePublishDate(d.PublishDate)
		if err != nil {
			continue
		}
		size, _ := strconv.ParseInt(strings.TrimSpace(d.ContentSize), 10, 64)
		out = append(out, Edition{
			DocID:           strings.TrimSpace(d.DocID),
			ConstructedName: strings.TrimSpace(d.ConstructedName),
			FriendlyName:    strings.TrimSpace(d.FriendlyName),
			PublishDate:     pub,
			Period:          period,
			Extension:       strings.ToLower(strings.TrimSpace(d.Extension)),
			ContentSize:     size,
			ReportTypeID:    strings.TrimSpace(d.ReportTypeID),
			SecurityStatus:  strings.TrimSpace(d.SecurityStatus),
			Revision:        revision,
		})
	}
	if len(out) == 0 {
		return nil, ErrNoEditions
	}
	SortEditions(out)
	return out, nil
}

// SortEditions orders editions oldest first by Period, then PublishDate, then
// DocID. The final DocID tiebreak makes the order total and therefore stable
// across runs even for the backfilled editions that share a PublishDate.
func SortEditions(eds []Edition) {
	slices.SortFunc(eds, func(a, b Edition) int {
		if c := a.Period.Compare(b.Period); c != 0 {
			return c
		}
		if c := a.PublishDate.Compare(b.PublishDate); c != 0 {
			return c
		}
		return strings.Compare(a.DocID, b.DocID)
	})
}

// Current reduces editions to one per period: the latest publication of each,
// which is the correction where one exists.
//
// The archive holds several corrected re-publications —
// GIS_Report_July_2020_CORRECTION2 supersedes ...CORRECTION supersedes
// GIS_Report_July_2020. Diffing every publication of a period against its
// neighbours would emit a spurious change burst for the correction and then
// another undoing it.
//
// The input must be sorted; [DecodeEditions] returns it sorted. The result is
// sorted oldest first.
func Current(eds []Edition) []Edition {
	byPeriod := make(map[Period]Edition, len(eds))
	for _, e := range eds {
		prev, seen := byPeriod[e.Period]
		if !seen {
			byPeriod[e.Period] = e
			continue
		}
		// Later publication wins; ties break on DocID for determinism.
		if c := e.PublishDate.Compare(prev.PublishDate); c > 0 ||
			(c == 0 && strings.Compare(e.DocID, prev.DocID) > 0) {
			byPeriod[e.Period] = e
		}
	}
	out := make([]Edition, 0, len(byPeriod))
	for _, e := range byPeriod {
		out = append(out, e)
	}
	SortEditions(out)
	return out
}

// DownloadURL is the artifact endpoint for an edition.
//
// mimic_duns=000000000 is required by the servlet and is the documented
// anonymous value; there is no key or session. The DocID is query-escaped
// rather than trusted: it arrives from a third-party response and is
// interpolated into a URL.
func (e Edition) DownloadURL() string {
	return downloadBase + url.QueryEscape(e.DocID)
}
