package sec

import (
	"time"
)

// Company is one filer resolved from a hit's display names.
type Company struct {
	// CIK is the filer's Central Index Key, zero-padded as EDGAR spells it.
	CIK string `json:"cik,omitempty"`
	// Name is the company name as displayed, whitespace-normalised.
	Name string `json:"name"`
	// Ticker is the exchange ticker when the display name carried one.
	Ticker string `json:"ticker,omitempty"`
}

// HitRecord is the one concrete payload of [DatasetHits]: one full-text-search
// match, i.e. one (query, filing document) pair.
//
// One struct per dataset is a core.Envelope requirement, not a style choice:
// RecordID and ContentHash are computed over the marshalled payload, so a
// second shape in the same dataset would make replays look like changes.
type HitRecord struct {
	// Query, QueryVersion and Phrase identify the search that produced the
	// match. Query is part of the natural key; Version 0 marks an ad-hoc
	// per-project query.
	Query        string `json:"query"`
	QueryVersion int    `json:"query_version,omitempty"`
	Phrase       string `json:"phrase"`
	// Forms is the form scope the query ran under.
	Forms []string `json:"forms,omitempty"`

	// HitID is EDGAR's document identity, "{accession}:{filename}".
	HitID string `json:"hit_id"`
	// Accession is the dashed accession number of the filing.
	Accession string `json:"accession_number"`
	// Document is the matched document's filename within the filing.
	Document string `json:"document"`

	// CIKs are the raw zero-padded filer CIKs; Companies pairs each with the
	// parsed name and ticker.
	CIKs      []string  `json:"ciks,omitempty"`
	Companies []Company `json:"companies,omitempty"`

	// RootForms is the form family; Form the exact variant; FileType and
	// FileDescription describe the matched document (e.g. "EX-10.1").
	RootForms       []string `json:"root_forms,omitempty"`
	Form            string   `json:"form,omitempty"`
	FileType        string   `json:"file_type,omitempty"`
	FileDescription string   `json:"file_description,omitempty"`

	// FileDate is the filing date, "YYYY-MM-DD" — the envelope's ObservedAt.
	FileDate     string `json:"file_date,omitempty"`
	PeriodEnding string `json:"period_ending,omitempty"`

	// Items are the 8-K item numbers, e.g. "1.01" (entry into a material
	// definitive agreement) — a cheap precision signal downstream.
	Items []string `json:"items,omitempty"`

	BizStates    []string `json:"biz_states,omitempty"`
	BizLocations []string `json:"biz_locations,omitempty"`
	IncStates    []string `json:"inc_states,omitempty"`
	FileNums     []string `json:"file_nums,omitempty"`
	SICs         []string `json:"sics,omitempty"`

	// ArchiveURL is the constructed document URL under /Archives/edgar/data.
	// Empty when the hit's coordinates could not form a safe URL; the record
	// is still emitted, because the identity and metadata remain evidence.
	ArchiveURL string `json:"archive_url,omitempty"`
}

// NaturalKey identifies a hit for upsert: the same document matched by two
// different queries is deliberately two records, because each query's match is
// separate evidence with a separate rationale.
func (r HitRecord) NaturalKey() []string {
	return []string{"fts", r.Query, r.HitID}
}

// ObservedAt parses the filing date. The zero time when EDGAR published none.
func (r HitRecord) ObservedAt() time.Time {
	t, err := time.Parse("2006-01-02", r.FileDate)
	if err != nil {
		return time.Time{}
	}
	return t
}

// NewHitRecord builds the payload for one hit under one query.
func NewHitRecord(spec QuerySpec, h Hit, archiveBase string) HitRecord {
	accession, document, err := SplitHitID(h.ID)
	if err != nil {
		// Fall back to the source's own accession; the record still has an
		// identity through the raw HitID.
		accession, document = h.Source.Accession, ""
	}
	rec := HitRecord{
		Query:           spec.Name,
		QueryVersion:    spec.Version,
		Phrase:          spec.Phrase,
		Forms:           spec.Forms,
		HitID:           h.ID,
		Accession:       accession,
		Document:        document,
		CIKs:            h.Source.CIKs,
		Companies:       Companies(h.Source),
		RootForms:       h.Source.RootForms,
		Form:            h.Source.Form,
		FileType:        h.Source.FileType,
		FileDescription: h.Source.FileDescription,
		FileDate:        h.Source.FileDate,
		PeriodEnding:    h.Source.PeriodEnding,
		Items:           h.Source.Items,
		BizStates:       h.Source.BizStates,
		BizLocations:    h.Source.BizLocations,
		IncStates:       h.Source.IncStates,
		FileNums:        h.Source.FileNums,
		SICs:            h.Source.SICs,
	}
	if len(h.Source.CIKs) > 0 && document != "" {
		if u, err := ArchiveURL(archiveBase, h.Source.CIKs[0], accession, document); err == nil {
			rec.ArchiveURL = u
		}
	}
	return rec
}
