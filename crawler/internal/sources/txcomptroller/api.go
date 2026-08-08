package txcomptroller

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
)

// The Comptroller open-data API speaks the DataTables server-side protocol:
// every column is described positionally as columns[i][data] plus a matching
// columns[i][search][*] pair, and both search keys are mandatory. Omitting
// search[regex] returns 400 with `"search.regex" is required`, which is the
// error a hand-rolled query hits first.

// APIPageLimit is the page size a paged pull requests.
//
// Contrary to docs/SOURCES.md, the API does NOT cap at 2,000 rows and DOES
// honour an offset: verified live on 2026-08-05, `length=5000` returned all
// 4,326 Chapter 380 rows in one response and `start=4320` returned the last
// six. The paging support is kept anyway — an undocumented cap that appears
// under load would otherwise truncate a pull silently — but a full pull still
// prefers the CSV mirror, which is one conditional request instead of three.
const APIPageLimit = 1000

// APIMaxPages bounds a paged pull so a source that ignores `start` cannot spin
// forever. At [APIPageLimit] rows a page this is 100,000 rows, far above the
// largest table.
const APIMaxPages = 100

// ErrAPIFailure is returned when the API answers with success=false.
var ErrAPIFailure = errors.New("txcomptroller: API reported failure")

// ErrNoProgress is returned when a paged pull stops advancing, which means the
// offset parameter is being ignored and the loop would otherwise not terminate.
var ErrNoProgress = errors.New("txcomptroller: paged pull made no progress")

// Query describes one API request.
type Query struct {
	// Table is the table to read.
	Table Table
	// Start is the zero-based row offset.
	Start int
	// Length is the maximum number of rows to return.
	Length int
	// ColumnFilters restricts rows by column value, keyed by API column name.
	// Values are substring matches, as the DataTables protocol defines them.
	ColumnFilters map[string]string
	// OrderColumn is the zero-based index into Table.APIColumns to sort by.
	OrderColumn int
	// OrderDesc sorts descending.
	OrderDesc bool
	// Draw is the DataTables request counter, echoed back in the response.
	Draw int
}

// Values encodes the query as the URL parameters the API requires.
//
// Every column gets a complete descriptor even when it has no filter: the API
// rejects a partial one. Parameters are emitted through url.Values, whose
// Encode sorts by key, so the same query always produces the same URL and a
// conditional request keyed on it stays stable.
func (q Query) Values() url.Values {
	v := url.Values{}
	draw := q.Draw
	if draw <= 0 {
		draw = 1
	}
	length := q.Length
	if length <= 0 {
		length = APIPageLimit
	}
	v.Set("draw", strconv.Itoa(draw))
	v.Set("start", strconv.Itoa(max(q.Start, 0)))
	v.Set("length", strconv.Itoa(length))
	v.Set("search[value]", "")
	v.Set("search[regex]", "false")

	order := q.OrderColumn
	if order < 0 || order >= len(q.Table.APIColumns) {
		order = 0
	}
	v.Set("order[0][column]", strconv.Itoa(order))
	if q.OrderDesc {
		v.Set("order[0][dir]", "desc")
	} else {
		v.Set("order[0][dir]", "asc")
	}

	for i, col := range q.Table.APIColumns {
		p := "columns[" + strconv.Itoa(i) + "]"
		v.Set(p+"[data]", col)
		v.Set(p+"[name]", "")
		v.Set(p+"[searchable]", "true")
		v.Set(p+"[orderable]", "true")
		v.Set(p+"[search][value]", q.ColumnFilters[col])
		v.Set(p+"[search][regex]", "false")
	}
	return v
}

// URL renders the full request URL under the given API base.
func (q Query) URL(base string) string {
	return q.Table.APIURL(base) + "?" + q.Values().Encode()
}

// APIResponse is the JSON envelope the Comptroller API returns.
type APIResponse struct {
	Draw            int               `json:"draw"`
	RecordsTotal    int               `json:"recordsTotal"`
	RecordsFiltered int               `json:"recordsFiltered"`
	Data            []map[string]any  `json:"data"`
	Success         bool              `json:"success"`
	Error           string            `json:"error,omitempty"`
	LastUpdated     string            `json:"lastUpdated,omitempty"`
	AltFieldNames   map[string]string `json:"altFieldNames,omitempty"`

	// downloadLinks is populated by UnmarshalJSON from the polymorphic
	// downloadLink field. Read it through DownloadLinks.
	downloadLinks []string
}

// DownloadLinks returns the CSV mirror URLs the API advertises.
//
// The field is polymorphic in the live API: the reinvestment-zone table returns
// an array of two URLs and JETI returns a bare string. A decoder that assumes
// either shape fails on the other, so both are accepted.
//
// Note that an advertised link is not necessarily a working one: JETI's returns
// AccessDenied. [Table.HasCSVMirror] records which are real.
func (r *APIResponse) DownloadLinks() []string { return r.downloadLinks }

// UnmarshalJSON decodes the envelope, tolerating the polymorphic downloadLink.
func (r *APIResponse) UnmarshalJSON(b []byte) error {
	type alias APIResponse // avoid recursing into this method
	var raw struct {
		alias
		DownloadLink json.RawMessage `json:"downloadLink"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return fmt.Errorf("txcomptroller: decoding API response: %w", err)
	}
	*r = APIResponse(raw.alias)
	r.downloadLinks = decodeDownloadLink(raw.DownloadLink)
	return nil
}

func decodeDownloadLink(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err == nil {
		return many
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil && one != "" {
		return []string{one}
	}
	return nil
}

// Rows converts the decoded JSON rows into the string-keyed shape the rest of
// the package works in, so an API pull and a CSV pull reach the same code.
//
// Numbers arrive as float64 through encoding/json; they are rendered without
// exponent or trailing zeros so that an identifier does not become "1.9813e+07".
func (r *APIResponse) Rows() []map[string]string {
	out := make([]map[string]string, 0, len(r.Data))
	for _, row := range r.Data {
		m := make(map[string]string, len(row))
		for k, v := range row {
			m[k] = stringify(v)
		}
		out = append(out, m)
	}
	return out
}

func stringify(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprint(t)
		}
		return string(b)
	}
}

// Validate checks the envelope for a reported failure.
func (r *APIResponse) Validate() error {
	if !r.Success {
		msg := r.Error
		if msg == "" {
			msg = "no error message supplied"
		}
		return fmt.Errorf("%w: %s", ErrAPIFailure, msg)
	}
	return nil
}
