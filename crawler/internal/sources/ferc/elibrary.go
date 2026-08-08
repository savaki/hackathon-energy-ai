package ferc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/field"
)

// DefaultELibraryBase is the eLibrary web API root, read from the application's
// own runtime configuration at /eLibrary/assets/config/app-settings.json on
// 2026-08-05.
const DefaultELibraryBase = "https://elibrary.ferc.gov/eLibraryWebAPI/api"

// ELibraryDateTypeFiled is the date field an eLibrary search filters on. The
// value is the application's own, taken from its bundle.
const ELibraryDateTypeFiled = "filed_date"

// eLibrary document categories. The pair below is what the application's
// default search sends.
const (
	CategoryIssuance  = "Issuance"
	CategorySubmittal = "Submittal"
)

var (
	// ErrELibrarySearchFailed is returned when eLibrary reports success=false.
	ErrELibrarySearchFailed = errors.New("ferc: eLibrary search failed")

	// ErrELibraryNoResults is returned when a search that should have matched
	// something returns success=true with zero hits.
	//
	// This is a real, reproducible behaviour rather than a hypothetical: on
	// 2026-08-05 every anonymous AdvancedSearch call returned
	// {"totalHits":0,"success":true}, including broad queries that the web UI
	// answers with thousands of documents. Treating a silent zero as a normal
	// empty result would let the docket feed report "no new filings" forever,
	// so it is surfaced as a distinct condition the caller must decide about.
	ErrELibraryNoResults = errors.New("ferc: eLibrary returned zero hits with success=true")
)

// ELibraryQuery is the AdvancedSearch request body.
//
// The field set and names are taken from the live application bundle, not from
// documentation. Two things about it will bite anyone who guesses:
//
//  1. String fields must be "" and not null. A null anywhere makes the service
//     answer 200 with
//     {"success":false,"errorMessage":"Object reference not set to an instance of an object."}.
//     [NewELibraryQuery] returns a body with every string already blank.
//  2. The accession number is spelled correctly here — accessionNumber — but
//     the document-download endpoint misspells it as acesssionNumber, with
//     three s. [DownloadPDFURL] matches the misspelling exactly, because that
//     is what the server accepts.
type ELibraryQuery struct {
	SearchText        string              `json:"searchText"`
	SearchFullText    bool                `json:"searchFullText"`
	SearchDescription bool                `json:"searchDescription"`
	DateSearches      []ELibraryDateRange `json:"dateSearches"`
	RelativeDateSea   []any               `json:"relativeDateSearches"`
	Categories        []string            `json:"categories"`
	Libraries         []string            `json:"libraries"`
	DocumentClass     []any               `json:"documentClass"`
	Affiliations      []ELibraryAffiliate `json:"affiliations"`
	DocketSearches    []ELibraryDocket    `json:"docketSearches"`
	FedRegisterCite   string              `json:"fedRegisterCite"`
	FedCourtCaseNum   string              `json:"fedCourtCaseNumber"`
	FERCCite          string              `json:"fercCite"`
	AccessionNumber   string              `json:"accessionNumber"`
	Opinion           string              `json:"opinion"`
	OrderNumber       string              `json:"orderNumber"`
	Docketed          string              `json:"docketed"`
	ParentAccession   string              `json:"parentAccessionNumber"`
	EFiling           bool                `json:"eFiling"`
	Availability      []string            `json:"availability"`
	ResultsPerPage    int                 `json:"resultsPerPage"`
	CurPage           int                 `json:"curPage"`
	SortBy            string              `json:"sortBy"`
	GroupBy           string              `json:"groupBy"`
	IdolResultID      string              `json:"idolResultID"`
	AllDates          bool                `json:"allDates"`
}

// ELibraryDateRange filters on a date field. Dates are "YYYY-MM-DD".
type ELibraryDateRange struct {
	DateType  string `json:"dateType"`
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

// ELibraryDocket filters on a docket number, optionally with sub-dockets.
type ELibraryDocket struct {
	DocketNumber     string   `json:"docketNumber"`
	SubDocketNumbers []string `json:"subDocketNumbers"`
}

// ELibraryAffiliate filters on a person or organisation associated with a
// filing. afType is the affiliation type.
type ELibraryAffiliate struct {
	AfType        string `json:"afType"`
	Affiliation   string `json:"affiliation"`
	LastName      string `json:"lastName"`
	FirstInitial  string `json:"firstInitial"`
	MiddleInitial string `json:"middleInitial"`
}

// NewELibraryQuery returns a query with every field at the value the service
// accepts: empty strings rather than nulls, empty slices rather than nils, and
// a 1-based page number.
//
// Always start from this rather than a zero ELibraryQuery: encoding/json writes
// a nil slice as null, and a null makes the service throw.
func NewELibraryQuery() ELibraryQuery {
	return ELibraryQuery{
		SearchText:      "",
		DateSearches:    []ELibraryDateRange{},
		RelativeDateSea: []any{},
		Categories:      []string{},
		Libraries:       []string{},
		DocumentClass:   []any{},
		Affiliations:    []ELibraryAffiliate{},
		DocketSearches:  []ELibraryDocket{},
		FedRegisterCite: "",
		FedCourtCaseNum: "",
		FERCCite:        "",
		AccessionNumber: "",
		Opinion:         "",
		OrderNumber:     "",
		Docketed:        "",
		ParentAccession: "",
		Availability:    []string{},
		ResultsPerPage:  50,
		CurPage:         1,
		SortBy:          "",
		GroupBy:         "",
		IdolResultID:    "",
	}
}

// WithFiledBetween filters to documents filed in a date range, inclusive.
func (q ELibraryQuery) WithFiledBetween(from, to time.Time) ELibraryQuery {
	q.DateSearches = []ELibraryDateRange{{
		DateType:  ELibraryDateTypeFiled,
		StartDate: from.UTC().Format("2006-01-02"),
		EndDate:   to.UTC().Format("2006-01-02"),
	}}
	q.Categories = []string{CategoryIssuance, CategorySubmittal}
	return q
}

// WithDocketPrefix filters to a docket number or prefix, e.g. "QF26" or "ER26".
func (q ELibraryQuery) WithDocketPrefix(prefix string) ELibraryQuery {
	q.DocketSearches = []ELibraryDocket{{
		DocketNumber:     strings.TrimSpace(prefix),
		SubDocketNumbers: []string{},
	}}
	return q
}

// WithPage sets the 1-based page and page size.
func (q ELibraryQuery) WithPage(page, perPage int) ELibraryQuery {
	if page < 1 {
		page = 1
	}
	if perPage > 0 {
		q.ResultsPerPage = perPage
	}
	q.CurPage = page
	return q
}

// ELibraryResponse is the AdvancedSearch response envelope.
type ELibraryResponse struct {
	SearchHits     []ELibraryHit `json:"searchHits"`
	TotalHits      int           `json:"totalHits"`
	NumHits        int           `json:"numHits"`
	Success        bool          `json:"success"`
	ErrorMessage   string        `json:"errorMessage"`
	SearchResultID string        `json:"searchResultId"`
}

// ELibraryHit is one search result.
//
// eLibrary's JSON keys are not stable across endpoints, so the fields carry
// several tags' worth of aliases via [ELibraryHit.UnmarshalJSON] rather than a
// single tag that would silently decode to the zero value.
type ELibraryHit struct {
	// AccessionNumber identifies the document. Note the correctly spelled field
	// here; see [DownloadPDFURL] for the endpoint that misspells it.
	AccessionNumber string `json:"accession_number"`
	// DocketFullNumber is the full docket, e.g. "QF26-1234-000".
	DocketFullNumber string `json:"docket_full_number"`
	// DocketFilingDate is the filing date as published.
	DocketFilingDate string `json:"docket_filing_date"`
	// Applicants is the applicant list, split from the comma-delimited field.
	Applicants []string `json:"applicants,omitempty"`
	// Description is the document description.
	Description string `json:"description,omitempty"`
	// Class and Type are eLibrary's own document classification.
	Class string `json:"class,omitempty"`
	Type  string `json:"type,omitempty"`
	// Availability is the access code: P public, C CEII, S protected,
	// N privileged.
	Availability string `json:"availability,omitempty"`
	// Raw is the hit exactly as returned, so nothing above is lossy.
	Raw map[string]any `json:"raw,omitempty"`
}

// UnmarshalJSON decodes a hit, accepting eLibrary's several spellings for the
// same concept.
func (h *ELibraryHit) UnmarshalJSON(b []byte) error {
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		return fmt.Errorf("ferc: decoding eLibrary hit: %w", err)
	}
	h.Raw = raw
	pick := func(keys ...string) string {
		for _, k := range keys {
			for rk, rv := range raw {
				if !strings.EqualFold(rk, k) {
					continue
				}
				if s, ok := rv.(string); ok && strings.TrimSpace(s) != "" {
					return field.Norm(s)
				}
			}
		}
		return ""
	}
	// Both spellings of "accession" are accepted: the API misspells it as
	// acesssionNumber in at least one place, and matching only the correct
	// spelling silently yields an empty document identifier.
	// Each list ends with this type's own JSON tag, so a hit that was marshalled
	// by this package and stored as a raw artifact decodes again on replay.
	// Without that, a re-parse of our own capture silently loses every field.
	h.AccessionNumber = pick("accessionNumber", "acesssionNumber", "AccessionNumber", "accession_number")
	h.DocketFullNumber = pick("DocketFullNumber", "docketFullNumber", "docketNumber", "docket_full_number")
	h.DocketFilingDate = pick("DocketFilingDate", "docketFilingDate", "filedDate", "docket_filing_date")
	h.Description = pick("Description", "documentDescription", "description")
	h.Class = pick("classType", "documentClass", "class")
	h.Type = pick("documentType", "type")
	h.Availability = pick("availCode", "availability")
	if list := pick("CommaDelimitedApplicantsList", "commaDelimitedApplicantsList"); list != "" {
		for _, part := range strings.Split(list, ",") {
			if p := field.Norm(part); p != "" {
				h.Applicants = append(h.Applicants, p)
			}
		}
	}
	if len(h.Applicants) == 0 {
		// The round-trip form: our own tag emits a JSON array.
		for rk, rv := range raw {
			if !strings.EqualFold(rk, "applicants") {
				continue
			}
			switch v := rv.(type) {
			case []any:
				for _, item := range v {
					if s, ok := item.(string); ok && field.Norm(s) != "" {
						h.Applicants = append(h.Applicants, field.Norm(s))
					}
				}
			case string:
				for _, part := range strings.Split(v, ",") {
					if p := field.Norm(part); p != "" {
						h.Applicants = append(h.Applicants, p)
					}
				}
			}
		}
	}
	return nil
}

// NaturalKey identifies a hit for upsert.
func (h ELibraryHit) NaturalKey() []string {
	return []string{"elibrary", h.AccessionNumber, h.DocketFullNumber}
}

// ELibraryClient queries eLibrary through the shared polite HTTP client.
type ELibraryClient struct {
	base string
	http core.HTTPClient
}

// NewELibraryClient returns a client. An empty base uses [DefaultELibraryBase].
func NewELibraryClient(base string, httpClient core.HTTPClient) *ELibraryClient {
	if base == "" {
		base = DefaultELibraryBase
	}
	return &ELibraryClient{base: strings.TrimSuffix(base, "/"), http: httpClient}
}

// SearchURL is the AdvancedSearch endpoint.
func (c *ELibraryClient) SearchURL() string { return c.base + "/Search/AdvancedSearch" }

// Search runs one AdvancedSearch.
//
// A response with success=true and zero hits returns [ErrELibraryNoResults]
// alongside the decoded response, so a caller can distinguish "genuinely
// nothing matched" from the anonymous-access behaviour described on
// [ErrELibraryNoResults]. The response is always returned, error or not.
func (c *ELibraryClient) Search(ctx context.Context, q ELibraryQuery) (*ELibraryResponse, error) {
	body, err := json.Marshal(q)
	if err != nil {
		return nil, fmt.Errorf("ferc: encoding eLibrary query: %w", err)
	}
	resp, err := c.http.Do(ctx, core.Request{
		Method: "POST",
		URL:    c.SearchURL(),
		Headers: map[string]string{
			"Content-Type": "application/json",
			"Accept":       "application/json",
		},
		Body: body,
	})
	if err != nil {
		return nil, fmt.Errorf("ferc: eLibrary search: %w", err)
	}
	var decoded ELibraryResponse
	if err := json.Unmarshal(resp.Body, &decoded); err != nil {
		return nil, fmt.Errorf("ferc: decoding eLibrary response: %w", err)
	}
	if !decoded.Success {
		msg := decoded.ErrorMessage
		if msg == "" {
			msg = "no message supplied"
		}
		hint := ""
		if strings.Contains(msg, "Object reference not set") {
			hint = " (a null string field in the request body causes this; build the query with NewELibraryQuery)"
		}
		return &decoded, fmt.Errorf("%w: %s%s", ErrELibrarySearchFailed, msg, hint)
	}
	if decoded.TotalHits == 0 && len(decoded.SearchHits) == 0 {
		return &decoded, ErrELibraryNoResults
	}
	return &decoded, nil
}

// NewDockets searches for filings in a date window under a docket prefix, which
// is the daily project-identifier feed: a new QF docket is a new qualifying
// facility being certified.
//
// docs/SOURCES.md names a GetATMSdocs endpoint for this. It does not exist:
// verified on 2026-08-05, every path under /api/Docket/ resolves to a default
// ASP.NET scaffold that returns ["value1","value2"] regardless of arguments.
// AdvancedSearch over a filed-date range is the working equivalent.
func (c *ELibraryClient) NewDockets(ctx context.Context, docketPrefix string, from, to time.Time) (*ELibraryResponse, error) {
	q := NewELibraryQuery().WithFiledBetween(from, to)
	if docketPrefix != "" {
		q = q.WithDocketPrefix(docketPrefix)
	}
	return c.Search(ctx, q)
}

// DownloadPDFURL returns the document-download URL for an accession number.
//
// The query parameter is spelled acesssionNumber, with three s. That is not a
// typo in this file: it is the spelling the live endpoint requires, confirmed
// in the eLibrary application bundle. Correcting it breaks the request.
func (c *ELibraryClient) DownloadPDFURL(accessionNumber string) string {
	return c.base + "/DownloadPDF?acesssionNumber=" + strings.TrimSpace(accessionNumber)
}
