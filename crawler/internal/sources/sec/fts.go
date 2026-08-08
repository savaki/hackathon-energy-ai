package sec

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DefaultFTSBase is the EDGAR full-text-search endpoint. It is the same API
// the public UI at https://www.sec.gov/edgar/search/ calls, covering filings
// from 2001 onward and refreshed continuously.
const DefaultFTSBase = "https://efts.sec.gov/LATEST/search-index"

// DefaultArchiveBase is the root under which hit documents are served. Only
// paths under /Archives/edgar/data are ever constructed; www.sec.gov's
// robots.txt allows that prefix explicitly (verified 2026-08-08).
const DefaultArchiveBase = "https://www.sec.gov/Archives"

// PageSize is the server's fixed page size. There is no size parameter: every
// non-final page carries exactly 100 hits (verified 2026-08-08), so the paging
// loop's short-page stop condition is grounded in observed behaviour, not a
// default we chose.
const PageSize = 100

// MaxResultWindow is Elasticsearch's from+size cap. A request with
// from=10000 answers "Result window is too large, from + size must be less
// than or equal to: [10000]" (verified 2026-08-08). A window whose total
// exceeds this cannot be paged to completion and must be split into narrower
// date windows instead.
const MaxResultWindow = 10000

// ErrFTS is wrapped by every full-text-search failure this file produces.
var ErrFTS = errors.New("sec: full-text search failed")

// SearchQuery is one full-text-search request.
type SearchQuery struct {
	// Phrase is matched exactly: it is sent wrapped in double quotes, which is
	// what the UI does for a quoted search.
	Phrase string
	// Forms restricts to these root form types, joined with commas.
	Forms []string
	// Since and Until bound file_date, inclusive, via
	// dateRange=custom&startdt=...&enddt=.... Both zero means all dates.
	Since, Until time.Time
	// From is the zero-based result offset; the server pages in steps of
	// [PageSize].
	From int
}

// URL renders the request against a base endpoint. Parameter order is
// url.Values' sorted order, so equal queries render byte-identical URLs -
// which is what makes conditional-request keys and test stubs keyed by URL
// stable.
func (q SearchQuery) URL(base string) string {
	v := url.Values{}
	phrase := strings.TrimSpace(q.Phrase)
	if !strings.HasPrefix(phrase, `"`) {
		phrase = `"` + phrase + `"`
	}
	v.Set("q", phrase)
	if len(q.Forms) > 0 {
		v.Set("forms", strings.Join(q.Forms, ","))
	}
	if !q.Since.IsZero() || !q.Until.IsZero() {
		v.Set("dateRange", "custom")
		if !q.Since.IsZero() {
			v.Set("startdt", q.Since.UTC().Format("2006-01-02"))
		}
		if !q.Until.IsZero() {
			v.Set("enddt", q.Until.UTC().Format("2006-01-02"))
		}
	}
	if q.From > 0 {
		v.Set("from", strconv.Itoa(q.From))
	}
	return strings.TrimSuffix(base, "/") + "?" + v.Encode()
}

// Response is the Elasticsearch-style search response, trimmed to what this
// package reads. It is also the shape of the stored raw artifact: a paged pull
// is re-materialised as one Response before storage, so a parse job never
// reassembles pages.
type Response struct {
	Took     int          `json:"took,omitempty"`
	TimedOut bool         `json:"timed_out,omitempty"`
	Hits     HitsEnvelope `json:"hits"`

	// ErrorType and ErrorMessage are set when the service answers with its
	// error shape ({"errorType":...,"errorMessage":...}) instead of hits, as
	// it does for an over-large result window. Decoding both shapes into one
	// struct means an error body cannot masquerade as an empty result.
	ErrorType    string `json:"errorType,omitempty"`
	ErrorMessage string `json:"errorMessage,omitempty"`
}

// Err returns the service-reported error, if the response carries one.
func (r *Response) Err() error {
	if r.ErrorType == "" {
		return nil
	}
	return fmt.Errorf("%w: %s: %s", ErrFTS, r.ErrorType, r.ErrorMessage)
}

// HitsEnvelope carries the total and the page of hits.
type HitsEnvelope struct {
	Total Total `json:"total"`
	Hits  []Hit `json:"hits"`
}

// Total is the hit count. Relation is "eq" for an exact count and "gte" once
// the count saturates [MaxResultWindow] - verified live: a query matching more
// than 10,000 documents reports {"value":10000,"relation":"gte"}.
type Total struct {
	Value    int    `json:"value"`
	Relation string `json:"relation"`
}

// Truncated reports whether the true total exceeds what paging can reach.
func (t Total) Truncated() bool { return t.Relation == "gte" || t.Value > MaxResultWindow }

// Hit is one search result: one document within one filing.
type Hit struct {
	// ID is "{accession-with-dashes}:{document filename}", e.g.
	// "0000950172-05-002035:was5260ex10-1.txt". It identifies the document,
	// and (query, ID) is the natural key of an emitted record.
	ID     string    `json:"_id"`
	Score  float64   `json:"_score,omitempty"`
	Source HitSource `json:"_source"`
}

// HitSource is the indexed filing metadata, field names as served.
type HitSource struct {
	// Accession is the dashed accession number ("adsh" in the source).
	Accession string `json:"adsh"`
	// CIKs are the zero-padded filer CIKs; a filing can have several filers.
	CIKs []string `json:"ciks"`
	// DisplayNames pair a company name with its CIK, e.g.
	// "ZOND PANAERO WINDSYSTEM PARTNERS I  (CIK 0000767404)"; see
	// [ParseDisplayName].
	DisplayNames []string `json:"display_names"`
	// RootForms is the form family, e.g. ["8-K"]; Form is the exact variant.
	RootForms []string `json:"root_forms"`
	Form      string   `json:"form"`
	// FileType and FileDescription describe the matched document within the
	// filing, e.g. "EX-10.1" / "EXHIBIT 10.1".
	FileType        string `json:"file_type"`
	FileDescription string `json:"file_description"`
	// FileDate is the filing date, "YYYY-MM-DD". It is what the incremental
	// window filters on and what checkpoints advance over.
	FileDate     string   `json:"file_date"`
	PeriodEnding string   `json:"period_ending"`
	Items        []string `json:"items"`
	BizStates    []string `json:"biz_states"`
	BizLocations []string `json:"biz_locations"`
	IncStates    []string `json:"inc_states"`
	FileNums     []string `json:"file_num"`
	SICs         []string `json:"sics"`
	// Sequence is the document's position within its filing. The live index
	// serves it as a bare number on some hits and a quoted string on others —
	// the first production run against all five default queries failed on a
	// string-typed sequence (observed 2026-08-08), so this field must accept
	// both shapes.
	Sequence FlexInt `json:"sequence"`
}

// FlexInt is an int that unmarshals from a JSON number, a quoted number, or
// null/empty (both become zero). EDGAR's full-text index is not consistent
// about which one it serves for the same field across hits.
type FlexInt int

// UnmarshalJSON implements json.Unmarshaler.
func (f *FlexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return fmt.Errorf("sec: sequence is neither a number nor a quoted number: %q", string(b))
	}
	*f = FlexInt(n)
	return nil
}

// DecodeResponse decodes a search response body, surfacing the service's own
// error shape as an error.
func DecodeResponse(body []byte) (*Response, error) {
	var r Response
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("%w: decoding response: %w", ErrFTS, err)
	}
	if err := r.Err(); err != nil {
		return nil, err
	}
	return &r, nil
}

// SplitHitID splits a hit identifier into its accession number and document
// filename.
func SplitHitID(id string) (accession, document string, err error) {
	accession, document, ok := strings.Cut(id, ":")
	if !ok || accession == "" || document == "" {
		return "", "", fmt.Errorf("sec: malformed hit id %q, want accession:filename", id)
	}
	return accession, document, nil
}

// displayNameRe matches the trailing "(CIK 0000767404)" of a display name.
var displayNameRe = regexp.MustCompile(`^(.*?)\s*\(CIK\s+(\d+)\)\s*$`)

// tickerRe matches a trailing "(ED)"-style ticker after the CIK suffix is
// removed. Tickers are 1-10 characters of upper-case letters, digits, dot or
// hyphen; requiring a leading letter keeps "(2024)" from parsing as one.
var tickerRe = regexp.MustCompile(`^(.*?)\s*\(([A-Z][A-Z0-9.\-]{0,9})\)$`)

// ParseDisplayName splits an EDGAR display name into company name, CIK and
// ticker. The observed forms (2026-08-08) are
//
//	"ZOND PANAERO WINDSYSTEM PARTNERS I  (CIK 0000767404)"
//	"CONSOLIDATED EDISON INC  (ED)  (CIK 0001047862)"
//
// The CIK keeps its zero padding: it is EDGAR's own spelling and other EDGAR
// APIs want it back padded. A name that does not match returns the input
// whitespace-normalised with an empty CIK, never an error - a cosmetic format
// change must not drop the record.
func ParseDisplayName(s string) (name, cik, ticker string) {
	name = strings.Join(strings.Fields(s), " ")
	m := displayNameRe.FindStringSubmatch(name)
	if m == nil {
		return name, "", ""
	}
	name, cik = strings.TrimSpace(m[1]), m[2]
	if t := tickerRe.FindStringSubmatch(name); t != nil {
		name, ticker = strings.TrimSpace(t[1]), t[2]
	}
	return name, cik, ticker
}

// Companies resolves a hit's display names against its CIK list.
//
// The display names are authoritative for the pairing - each carries its own
// CIK - and the positional ciks array fills in when a display name arrives
// without one, which guards against a format drift costing us the join key.
func Companies(src HitSource) []Company {
	out := make([]Company, 0, len(src.DisplayNames))
	for i, dn := range src.DisplayNames {
		name, cik, ticker := ParseDisplayName(dn)
		if cik == "" && i < len(src.CIKs) {
			cik = src.CIKs[i]
		}
		out = append(out, Company{CIK: cik, Name: name, Ticker: ticker})
	}
	return out
}

// ErrBadArchivePath is returned when a hit's coordinates cannot form a safe
// /Archives/edgar/data URL.
var ErrBadArchivePath = errors.New("sec: cannot construct a safe archive URL")

// ArchiveURL constructs the canonical document URL for a hit:
//
//	{base}/edgar/data/{cik}/{accession-no-dashes}/{filename}
//
// Verified live 2026-08-08: the unpadded-CIK form answers 200. The filename
// comes from search results - external input - so anything that could step
// outside the /Archives/edgar/data prefix is rejected rather than sanitised.
func ArchiveURL(base, cik, accession, document string) (string, error) {
	c := strings.TrimLeft(strings.TrimSpace(cik), "0")
	if c == "" {
		if strings.TrimSpace(cik) == "" {
			return "", fmt.Errorf("%w: empty CIK", ErrBadArchivePath)
		}
		c = "0"
	}
	if !isDigits(c) {
		return "", fmt.Errorf("%w: CIK %q is not numeric", ErrBadArchivePath, cik)
	}
	acc := strings.ReplaceAll(strings.TrimSpace(accession), "-", "")
	if acc == "" || !isDigits(acc) {
		return "", fmt.Errorf("%w: accession %q is not numeric", ErrBadArchivePath, accession)
	}
	doc := strings.TrimSpace(document)
	if doc == "" || strings.ContainsAny(doc, "/\\?#") || strings.Contains(doc, "..") {
		return "", fmt.Errorf("%w: document filename %q", ErrBadArchivePath, document)
	}
	return strings.TrimSuffix(base, "/") + "/edgar/data/" + c + "/" + acc + "/" + doc, nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
