package puct

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/htmltable"
)

// Source is the publisher key carried on every emitted record.
const Source = "puct"

// DefaultBaseURL is the Interchange origin. It is a field on both crawler
// configs so tests can point at an httptest server.
const DefaultBaseURL = "https://interchange.puc.texas.gov"

// Interchange paths. The distinction between them is the single most
// expensive thing to get wrong in this source; see the package doc.
const (
	// PathDailyFilings returns the daily filings results table. This is the
	// daily trigger.
	PathDailyFilings = "/search/dailyfilings/"
	// PathFilings returns the filings results table for a docket search.
	// Verified live: 200 with the results table, contradicting docs/SOURCES.md.
	PathFilings = "/search/filings/"
	// PathSearchRedirect is the form's action. It always answers 302 with a
	// Location pointing at PathFilings, normalising the query string on the
	// way. It never returns results itself.
	PathSearchRedirect = "/search/search/"
	// PathDocuments lists the documents attached to one filing item.
	PathDocuments = "/search/documents/"
	// PathDailyWrong is the path docs/SOURCES.md warns about. It answers 200
	// with the empty search form rather than an error, which is why parsing
	// validates the header set rather than the status code. Exported so the
	// trap is greppable and testable, never to be fetched deliberately.
	PathDailyWrong = "/search/daily/"
)

// DocumentPrefix is the path under which filing documents are served.
const DocumentPrefix = "/Documents/"

// Dataset names for the records this package emits.
const (
	DatasetDailyFiling  = "daily_filing"
	DatasetDocketFiling = "docket_filing"
	// DatasetInterconnectionAgreement carries the structured parties parsed
	// out of an interconnection-agreement filing description.
	DatasetInterconnectionAgreement = "interconnection_agreement"
)

// SchemaVersion is the payload schema version stamped on every envelope.
const SchemaVersion = 1

// DailyColumns are the daily filings table headers, verbatim and in order.
var DailyColumns = []string{
	"Control Number", "Item Number", "Item Type", "Date Filed",
	"Utility Type", "Filing Party", "Filing Description",
}

// DocketColumns are the docket search results table headers, verbatim and in
// order. They are NOT the same as [DailyColumns] — the docket view drops the
// control number (it is implied by the query) and the utility type, and renames
// the rest.
var DocketColumns = []string{
	"Item", "File Stamp", "Party", "Item Type", "Filing Description",
}

// Sentinel errors. Classify with errors.Is.
var (
	// ErrNoResultsTable means the fetched page did not contain the expected
	// results table. It is the guard against PathDailyWrong and against a
	// silent site redesign: both answer 200, and both would otherwise be
	// reported as "zero filings today".
	ErrNoResultsTable = errors.New("puct: results table not found")
	// ErrBadJob means the job's Params are missing or malformed.
	ErrBadJob = errors.New("puct: malformed job")
)

// NoResultsTableError names the page that lacked a results table and the
// headers that were found instead, so a site redesign is diagnosable from the
// log line alone.
type NoResultsTableError struct {
	URL      string
	Want     []string
	GotFirst []string
	Tables   int
}

// Error implements error.
func (e *NoResultsTableError) Error() string {
	got := "none"
	if len(e.GotFirst) > 0 {
		got = strings.Join(e.GotFirst, " | ")
	}
	return fmt.Sprintf("puct: results table not found at %s: wanted columns [%s], "+
		"found %d table(s), first header [%s]",
		e.URL, strings.Join(e.Want, " | "), e.Tables, got)
}

// Unwrap allows errors.Is(err, ErrNoResultsTable).
func (e *NoResultsTableError) Unwrap() error { return ErrNoResultsTable }

// ErrAllRowsDropped means a results table was found and its headers matched,
// but not one of its rows produced a usable natural key.
//
// This is a distinct failure from [ErrNoResultsTable] and a more insidious one.
// Header matching only proves the column *labels* are unchanged; if the agency
// reshuffles which column holds the control or item number — or wraps the value
// in markup the flattener drops — every row silently fails its key check and the
// crawler reports a cheerful "0 filings" success. That is the same class of
// silent zero as the 200-with-a-search-form trap, and it gets the same
// treatment: fail loudly and name the page.
var ErrAllRowsDropped = errors.New("puct: every row in the results table lacked a natural key")

// AllRowsDroppedError reports that no row of a matched table was usable.
type AllRowsDroppedError struct {
	// Dataset is which feed produced it.
	Dataset string
	// URL is the page the rows came from.
	URL string
	// Rows is how many rows the table held.
	Rows int
}

// Error implements error.
func (e *AllRowsDroppedError) Error() string {
	return fmt.Sprintf("puct: %s: results table at %s held %d row(s) but none carried a "+
		"control/item number; the column headers still match, so the values have moved",
		e.Dataset, e.URL, e.Rows)
}

// Unwrap allows errors.Is(err, ErrAllRowsDropped).
func (e *AllRowsDroppedError) Unwrap() error { return ErrAllRowsDropped }

// isSpannedRow reports whether every column of a row carries the same value,
// which is what a full-width cell looks like after colspan expansion.
//
// The Interchange puts its pager inside the results <table>:
//
//	<tr><td colspan="7">«« « 1 2 » »» Export to Excel</td></tr>
//
// htmltable correctly expands that across all seven columns, so the row arrives
// with a non-empty "Item Number" and passes a naive natural-key check. On the
// real 2,000-row docket page that produced 2,001 filings, the extra one being a
// record whose control number, party and description were all
// "«« « 1 2 » »» Export to Excel".
//
// Detection is structural rather than a match on the pager's text: it does not
// care what the row says, only that one cell was stretched across the table, so
// a redesigned pager, an "Export to Excel" bar or a "no records found" banner
// are all caught by the same rule. A genuine data row cannot trip it — that
// would need the item number, file stamp, party and description to be byte-identical.
func isSpannedRow(m map[string]string, cols []string) bool {
	if len(cols) < 2 {
		return false
	}
	first, ok := m[cols[0]]
	if !ok || strings.TrimSpace(first) == "" {
		return false
	}
	for _, c := range cols[1:] {
		if m[c] != first {
			return false
		}
	}
	return true
}

// minRowsForDropCheck is how many rows a table must hold before "none of them
// were usable" is treated as drift rather than as an ordinary empty result.
//
// A results page for a quiet day legitimately contains a couple of non-data
// rows — the pager lives inside the same <table>, and colspan expansion turns it
// into a full-width row — so a threshold of one would fire on healthy pages. At
// three the check cannot fire on an empty day but still catches the case that
// matters: a 2,000-row docket page yielding nothing.
const minRowsForDropCheck = 3

// checkNotAllDropped reports drift when a matched table yielded no usable rows.
func checkNotAllDropped(dataset, sourceURL string, rows, kept int) error {
	if kept > 0 || rows < minRowsForDropCheck {
		return nil
	}
	return &AllRowsDroppedError{Dataset: dataset, URL: sourceURL, Rows: rows}
}

// BuildFilingsQuery builds the COMPLETE filings-search parameter set.
//
// The live form (<form action="/search/search/" method="get">) carries exactly
// twelve named fields. Every one is sent, empty values included: the server
// treats a partial submission as a fresh search and answers 302 back to the
// form, so an incomplete parameter set silently yields no data.
//
// page is 1-based; page <= 1 omits the Page parameter, matching the URL the
// site itself generates for the first page.
func BuildFilingsQuery(controlNumber string, page int) url.Values {
	v := url.Values{}
	// Every field on the real form, in form order. Do not prune the empties.
	for _, k := range []string{
		"UtilityType", "ControlNumber", "ItemMatch", "FilingParty", "DocumentType",
		"ItemNumber", "DateFiledFrom", "DateFiledTo", "Description",
		"FilingDescription", "UtilityName", "CCN_REG_NUM",
	} {
		v.Set(k, "")
	}
	v.Set("ControlNumber", controlNumber)
	v.Set("ItemMatch", "Equal")
	v.Set("SortOrder", "Ascending")
	if page > 1 {
		v.Set("Page", fmt.Sprint(page))
	}
	return v
}

// BuildDailyQuery builds the daily-filings parameter set for an inclusive date
// range. utilityType is the single-letter code ("E" for electric); empty means
// every utility type.
//
// Dates are formatted MM/DD/YYYY, which is the only format the endpoint
// accepts.
func BuildDailyQuery(from, to time.Time, utilityType string) url.Values {
	v := url.Values{}
	v.Set("DateFiledFrom", from.Format(DateLayout))
	v.Set("DateFiledTo", to.Format(DateLayout))
	v.Set("UtilityType", utilityType)
	return v
}

// DateLayout is the date format the Interchange accepts and emits.
const DateLayout = "1/2/2006"

// DateLayoutPadded is the zero-padded form used in query strings. The endpoint
// accepts either; the site's own links use this one.
const DateLayoutPadded = "01/02/2006"

// DocumentURL returns the URL of one filing document.
//
// The pattern is /Documents/{ControlNumber}_{ItemNumber}_{DocumentId}.{EXT}.
// ext is not always PDF — ZIP is common for large filings, verified live on
// 35077 item 2000 — so callers must pass the extension from the documents
// listing rather than assuming. A leading dot on ext is accepted and ignored.
func DocumentURL(baseURL, controlNumber, itemNumber, documentID, ext string) string {
	ext = strings.TrimPrefix(strings.TrimSpace(ext), ".")
	if ext == "" {
		ext = "PDF"
	}
	return strings.TrimSuffix(baseURL, "/") + DocumentPrefix +
		controlNumber + "_" + itemNumber + "_" + documentID + "." + strings.ToUpper(ext)
}

// Document is one row of a filing's documents listing.
type Document struct {
	// Name is the document's displayed name, conventionally
	// {ControlNumber}_{ItemNumber}_{DocumentId}.
	Name string `json:"name"`
	// Description is the page range or free text the filer supplied.
	Description string `json:"description,omitempty"`
	// Type is the file extension as the site reports it, e.g. "PDF", "ZIP".
	Type string `json:"type,omitempty"`
	// URL is the absolute document URL taken from the page. It is preferred
	// over reconstructing one with [DocumentURL].
	URL string `json:"url,omitempty"`
	// DocumentID is the third component of the file name, when parseable.
	DocumentID string `json:"document_id,omitempty"`
}

// ParseDocuments extracts the documents listing for one filing item.
//
// The listing table has headers Name, Description, Type and links to absolute
// URLs under [DocumentPrefix]. Returns an empty slice, not an error, when the
// item has no attached documents — that is a normal state for a placeholder
// item.
//
// The href is recovered from the raw markup and matched to its row by document
// name rather than by position, because htmltable flattens cells to text and a
// positional zip would mis-assign every URL if the listing ever grows a column.
func ParseDocuments(r io.Reader, sourceURL string) ([]Document, error) {
	body, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("puct: reading documents page %s: %w", sourceURL, err)
	}
	tables, err := htmltable.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("puct: parsing documents page %s: %w", sourceURL, err)
	}
	t, ok := htmltable.FindByHeaders(tables, "Name", "Type")
	if !ok {
		return nil, nil
	}
	links := documentLinks(body)
	out := make([]Document, 0, len(t.Rows))
	for _, m := range t.RowMaps() {
		d := Document{
			Name:        strings.TrimSpace(m["Name"]),
			Description: strings.TrimSpace(m["Description"]),
			Type:        strings.TrimSpace(m["Type"]),
		}
		if u, ok := links[strings.ToUpper(d.Name)]; ok {
			d.URL = u
			if d.Type == "" {
				d.Type = strings.TrimPrefix(strings.ToUpper(path.Ext(u)), ".")
			}
		}
		if _, _, id, ok := splitDocumentName(d.Name); ok {
			d.DocumentID = id
		}
		if d.Name == "" && d.URL == "" {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

// splitDocumentName decomposes {control}_{item}_{docid} into its parts.
func splitDocumentName(name string) (control, item, docID string, ok bool) {
	base := strings.TrimSuffix(name, path.Ext(name))
	parts := strings.Split(base, "_")
	if len(parts) != 3 {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

// artifactKey builds the raw object-store key for one captured page, matching
// the layout in docs/ARCHITECTURE.md:
//
//	raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/{sha256[:12]}-{name}
//
// The hash is over the body, so re-fetching unchanged bytes rewrites the same
// key instead of accumulating duplicates.
func artifactKey(dataset string, fetchedAt time.Time, body []byte, name string) string {
	sum := sha256.Sum256(body)
	return fmt.Sprintf("raw/%s/%s/%s/%s-%s",
		Source, dataset, fetchedAt.UTC().Format("2006/01/02"),
		hex.EncodeToString(sum[:])[:12], name)
}

// jobID derives the deterministic job identifier the architecture requires:
// a hash of source, kind and the params in sorted order, so that re-enqueueing
// identical work is detectable.
func jobID(source string, kind core.JobKind, params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	fmt.Fprintf(h, "%s\x1f%s", source, kind)
	for _, k := range keys {
		fmt.Fprintf(h, "\x1f%s\x1e%s", k, params[k])
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// newJob builds a job with a deterministic ID.
func newJob(source string, kind core.JobKind, priority int, params map[string]string) core.Job {
	return core.Job{
		ID:       jobID(source, kind, params),
		Source:   source,
		Kind:     kind,
		Params:   params,
		Priority: priority,
	}
}

// fetchPage retrieves one results page and stores the bytes verbatim before
// anything parses them, so a parser fix is replayable against what we already
// hold. It returns the stored key alongside the response.
func fetchPage(ctx context.Context, deps core.Deps, dataset, rawURL, name string) (*core.Response, string, error) {
	resp, err := deps.HTTP.Do(ctx, core.Request{Method: "GET", URL: rawURL})
	if err != nil {
		return resp, "", fmt.Errorf("puct: fetching %s: %w", rawURL, err)
	}
	if resp.NotModified && len(resp.Body) == 0 {
		return resp, "", nil
	}
	key := artifactKey(dataset, resp.FetchedAt, resp.Body, name)
	meta := map[string]string{
		"source_url": resp.FinalURL,
		"fetched_at": resp.FetchedAt.UTC().Format(time.RFC3339),
		"source":     Source,
		"dataset":    dataset,
	}
	if err := deps.Store.Put(ctx, key, strings.NewReader(string(resp.Body)), meta); err != nil {
		return resp, "", fmt.Errorf("puct: storing %s: %w", key, err)
	}
	return resp, key, nil
}

// loadArtifact reads back the bytes a fetch job stored, with its provenance
// metadata. A parse job works only from stored bytes; it never re-fetches.
func loadArtifact(ctx context.Context, deps core.Deps, key string) ([]byte, map[string]string, error) {
	rc, err := deps.Store.Get(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("puct: reading artifact %s: %w", key, err)
	}
	defer func() { _ = rc.Close() }()
	body, err := io.ReadAll(rc)
	if err != nil {
		return nil, nil, fmt.Errorf("puct: reading artifact %s: %w", key, err)
	}
	meta, err := deps.Store.Meta(ctx, key)
	if err != nil {
		// Metadata is provenance, not payload. Losing it is worth a warning,
		// not a failed parse of bytes we already hold.
		meta = nil
	}
	return body, meta, nil
}

// metaString reads a key from artifact metadata, tolerating nil.
func metaString(meta map[string]string, key string) string {
	if meta == nil {
		return ""
	}
	return meta[key]
}

// metaTime reads an RFC3339 timestamp from artifact metadata.
func metaTime(meta map[string]string, key string, fallback time.Time) time.Time {
	s := metaString(meta, key)
	if s == "" {
		return fallback
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return fallback
	}
	return t
}

// findResultsTable selects a results table by its header set and fails loudly
// when it is absent. Selecting by headers rather than by index is deliberate:
// the Interchange wraps its results in layout tables that change between
// releases, and a positional selector breaks silently while this one names the
// problem.
func findResultsTable(body []byte, sourceURL string, want []string) (htmltable.Table, error) {
	tables, err := htmltable.Parse(strings.NewReader(string(body)))
	if err != nil {
		return htmltable.Table{}, fmt.Errorf("puct: parsing %s: %w", sourceURL, err)
	}
	t, ok := htmltable.FindByHeaders(tables, want...)
	if !ok {
		e := &NoResultsTableError{URL: sourceURL, Want: want, Tables: len(tables)}
		for _, c := range tables {
			if len(c.Header) > 0 {
				e.GotFirst = c.Header
				break
			}
		}
		return htmltable.Table{}, e
	}
	return t, nil
}

// documentLinks maps an upper-cased document base name to its absolute URL,
// harvested from every anchor on the page whose target sits under
// [DocumentPrefix].
func documentLinks(body []byte) map[string]string {
	out := map[string]string{}
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return out
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.DataAtom == atom.A {
			for _, a := range n.Attr {
				if a.Key != "href" || !strings.Contains(a.Val, DocumentPrefix) {
					continue
				}
				base := path.Base(a.Val)
				name := strings.TrimSuffix(base, path.Ext(base))
				out[strings.ToUpper(name)] = a.Val
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

// pageLinks returns the 1-based page numbers reachable from a results page's
// pager, harvested from anchors carrying a Page query parameter.
func pageLinks(body []byte) []int {
	seen := map[int]bool{}
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.DataAtom == atom.A {
			for _, a := range n.Attr {
				if a.Key != "href" {
					continue
				}
				u, err := url.Parse(a.Val)
				if err != nil {
					continue
				}
				if p := u.Query().Get("Page"); p != "" {
					if n, err := strconv.Atoi(p); err == nil && n > 0 {
						seen[n] = true
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	out := make([]int, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}
