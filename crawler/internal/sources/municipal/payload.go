package municipal

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// soqlTimeLayout is the Socrata floating-timestamp layout, used both for
// parsing row values and for formatting cursor literals into $where clauses.
const soqlTimeLayout = "2006-01-02T15:04:05.000"

// chicago is the zone the datasets' floating timestamps are wall-clock times
// in. Same decision, and same fallback, as the tceq package: an unlocatable
// tzdata is at most an hour wrong across a DST boundary, where defaulting to
// UTC would be wrong by a working day.
var chicago = mustLoadChicago()

func mustLoadChicago() *time.Location {
	if loc, err := time.LoadLocation("America/Chicago"); err == nil {
		return loc
	}
	return time.FixedZone("CST", -6*60*60)
}

// Permit is the emitted payload for one municipal permit — the single
// concrete payload type for the "permits_commercial" dataset, as core.Envelope
// requires.
//
// It is one shape for every city: the catalog's [FieldMap] reconciles column
// names on the way in, so consumers never see per-city spellings. Raw carries
// the row as published, so nothing the mapping does not model is lost.
type Permit struct {
	// City, Host and DatasetID identify the issuing municipality and the
	// dataset the row came from. Host and DatasetID are part of the natural
	// key: permit numbers are only unique within one city's system.
	City      string `json:"city"`
	Host      string `json:"host"`
	DatasetID string `json:"dataset_id"`

	// PermitNumber is the city's own identifier, e.g. "2026-099917 BP".
	PermitNumber string `json:"permit_number"`

	PermitType        string `json:"permit_type,omitempty"`
	PermitTypeDesc    string `json:"permit_type_desc,omitempty"`
	PermitClass       string `json:"permit_class,omitempty"`
	PermitClassMapped string `json:"permit_class_mapped,omitempty"`
	WorkClass         string `json:"work_class,omitempty"`
	Description       string `json:"description,omitempty"`
	// ProjectName is the dataset's project/location label (Austin:
	// permit_location, whose display label is "Project Name").
	ProjectName string `json:"project_name,omitempty"`
	Status      string `json:"status,omitempty"`

	// AppliedDate, IssueDate and ExpiresDate are ISO dates (YYYY-MM-DD).
	// AppliedDate is the origination signal: it is when the project surfaced
	// at the city, usually days before issue.
	AppliedDate string `json:"applied_date,omitempty"`
	IssueDate   string `json:"issue_date,omitempty"`
	ExpiresDate string `json:"expires_date,omitempty"`

	// Valuations are pointers because zero dollars and "not reported" are
	// different facts, and Socrata omits null keys entirely.
	TotalValuation      *float64 `json:"total_valuation,omitempty"`
	BuildingValuation   *float64 `json:"building_valuation,omitempty"`
	ElectricalValuation *float64 `json:"electrical_valuation,omitempty"`

	// Latitude and Longitude geolocate the site. Zero means missing — see
	// [Permit.HasCoordinates].
	Latitude  float64 `json:"latitude,omitempty"`
	Longitude float64 `json:"longitude,omitempty"`

	Address     string `json:"address,omitempty"`
	AddressCity string `json:"address_city,omitempty"`
	Zip         string `json:"zip,omitempty"`

	ContractorCompany string `json:"contractor_company,omitempty"`
	ContractorTrade   string `json:"contractor_trade,omitempty"`
	ApplicantOrg      string `json:"applicant_org,omitempty"`

	// Link is the city's own permit page — the "here is the filing" pointer.
	Link string `json:"link,omitempty"`

	// Energy is the derived relevance tag block. All commercial permits are
	// emitted; this is how downstream ranks them. See [DeriveEnergyRelevance].
	Energy EnergyRelevance `json:"energy"`

	// Raw is the row as published, keyed by the source's own column names,
	// scalar values only. Socrata's ":"-prefixed computed-region columns are
	// dropped — they are portal-side geo joins that can change when the city
	// edits a region set, which would churn every content hash for data
	// nobody published.
	Raw map[string]string `json:"raw"`

	// ObservedAt is the source's own notion of when the fact became true:
	// the application date, falling back to the issue date. It lives on the
	// envelope, not in the payload JSON.
	ObservedAt time.Time `json:"-"`

	// appliedRaw is the verbatim applieddate literal, kept for the cursor.
	appliedRaw string
}

// NaturalKey returns the parts the deterministic RecordID derives from:
// (host, dataset id, permit number). Permit numbers repeat across cities, so
// the dataset coordinates are load-bearing, not decorative.
func (p Permit) NaturalKey() []string {
	return []string{p.Host, p.DatasetID, p.PermitNumber}
}

// HasCoordinates reports whether the record carries a usable location. A
// record at 0,0 is missing coordinates, not sited in the Gulf of Guinea.
func (p Permit) HasCoordinates() bool {
	return p.Latitude != 0 || p.Longitude != 0
}

// Page is the decoded content of one stored page artifact.
type Page struct {
	// Permits are the mapped rows, in source order.
	Permits []Permit
	// MaxApplied is the largest applieddate literal on the page, verbatim,
	// for advancing the checkpoint. Empty when no row carried one.
	MaxApplied string
	// SkippedNoKey counts rows dropped because they carried no permit
	// number. A record that cannot be keyed cannot be upserted.
	SkippedNoKey int
	// Duplicates counts rows dropped because their permit number already
	// appeared earlier in the same page.
	Duplicates int
}

// DecodePage decodes one stored Socrata page (a JSON array of row objects)
// into permits, using the entry's field mapping. It is the pure function the
// parse path and the tests share; it touches no store and no network.
func DecodePage(body []byte, entry DatasetEntry) (Page, error) {
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		return Page{}, fmt.Errorf("municipal: %s: decoding page: %w", entry.Key(), err)
	}
	page := Page{Permits: make([]Permit, 0, len(rows))}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		p := buildPermit(entry, row)
		if p.PermitNumber == "" {
			page.SkippedNoKey++
			continue
		}
		if seen[p.PermitNumber] {
			page.Duplicates++
			continue
		}
		seen[p.PermitNumber] = true
		if CompareApplied(p.appliedRaw, page.MaxApplied) > 0 {
			page.MaxApplied = p.appliedRaw
		}
		page.Permits = append(page.Permits, p)
	}
	return page, nil
}

// buildPermit maps one Socrata row through the entry's field mapping.
func buildPermit(entry DatasetEntry, row map[string]json.RawMessage) Permit {
	f := entry.Fields
	p := Permit{
		City:              entry.City,
		Host:              entry.Host,
		DatasetID:         entry.DatasetID,
		PermitNumber:      rowString(row, f.PermitNumber),
		PermitType:        rowString(row, f.PermitType),
		PermitTypeDesc:    rowString(row, f.PermitTypeDesc),
		PermitClass:       rowString(row, f.PermitClass),
		PermitClassMapped: rowString(row, f.PermitClassMapped),
		WorkClass:         rowString(row, f.WorkClass),
		Description:       rowString(row, f.Description),
		ProjectName:       rowString(row, f.ProjectName),
		Status:            rowString(row, f.Status),
		Address:           rowString(row, f.Address),
		AddressCity:       rowString(row, f.AddressCity),
		Zip:               rowString(row, f.Zip),
		ContractorCompany: rowString(row, f.ContractorCompany),
		ContractorTrade:   rowString(row, f.ContractorTrade),
		ApplicantOrg:      rowString(row, f.ApplicantOrg),
		Link:              rowURL(row, f.Link),
		Raw:               rawScalars(row),
	}
	p.TotalValuation = rowFloat(row, f.TotalValuation)
	p.BuildingValuation = rowFloat(row, f.BuildingValuation)
	p.ElectricalValuation = rowFloat(row, f.ElectricalValuation)
	if v := rowFloat(row, f.Latitude); v != nil {
		p.Latitude = *v
	}
	if v := rowFloat(row, f.Longitude); v != nil {
		p.Longitude = *v
	}

	p.appliedRaw = rowString(row, f.AppliedDate)
	applied := parseFloating(p.appliedRaw)
	issued := parseFloating(rowString(row, f.IssueDate))
	expires := parseFloating(rowString(row, f.ExpiresDate))
	p.AppliedDate = isoDate(applied)
	p.IssueDate = isoDate(issued)
	p.ExpiresDate = isoDate(expires)

	// ObservedAt prefers the application date — the event — over the issue
	// date, which is administrative. Both absent leaves it zero.
	switch {
	case !applied.IsZero():
		p.ObservedAt = applied
	case !issued.IsZero():
		p.ObservedAt = issued
	}

	p.Energy = DeriveEnergyRelevance(p.Description, p.WorkClass, p.ProjectName)
	return p
}

// parseFloating parses a Socrata floating timestamp as an America/Chicago
// wall-clock time. A blank or unparseable value returns the zero time: a
// missing date is real data here.
func parseFloating(v string) time.Time {
	v = field.Norm(v)
	if v == "" {
		return time.Time{}
	}
	if t, err := time.ParseInLocation(soqlTimeLayout, v, chicago); err == nil {
		return t
	}
	if t, err := field.DateIn(v, chicago); err == nil {
		return t
	}
	return time.Time{}
}

func isoDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02")
}

// rowString reads one cell as normalised text. Socrata serves most values as
// JSON strings — including numbers like "latitude":"30.36" — but genuinely
// numeric columns can arrive as JSON numbers, so both are accepted.
func rowString(row map[string]json.RawMessage, name string) string {
	if name == "" {
		return ""
	}
	raw, ok := row[name]
	if !ok {
		return ""
	}
	return field.Norm(scalarString(raw))
}

// scalarString renders a JSON scalar token as text. Objects and arrays yield
// "" — they are handled by the callers that expect them.
func scalarString(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" ||
		strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return ""
	}
	return trimmed // number or bool literal
}

// rowFloat reads one cell as a number, returning nil for absent or blank so
// that "not reported" stays distinguishable from zero.
func rowFloat(row map[string]json.RawMessage, name string) *float64 {
	s := rowString(row, name)
	if s == "" {
		return nil
	}
	f, err := field.Float(s)
	if err != nil {
		return nil
	}
	return &f
}

// rowURL unwraps a Socrata url column, which is served as {"url": "..."}.
// A plain string value is accepted too, against the day a city publishes the
// link as text.
func rowURL(row map[string]json.RawMessage, name string) string {
	if name == "" {
		return ""
	}
	raw, ok := row[name]
	if !ok {
		return ""
	}
	var obj struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && obj.URL != "" {
		return field.Norm(obj.URL)
	}
	return field.Norm(scalarString(raw))
}

// rawScalars copies the row's scalar cells, keyed by the source's own column
// names. Dropped: blank values; ":"-prefixed Socrata computed columns (portal
// geo joins, not published data — carrying them would churn content hashes);
// and non-scalar values, except that a url object contributes its url string.
func rawScalars(row map[string]json.RawMessage) map[string]string {
	out := make(map[string]string, len(row))
	for k, raw := range row {
		if strings.HasPrefix(k, ":") {
			continue
		}
		v := scalarString(raw)
		if v == "" {
			var obj struct {
				URL string `json:"url"`
			}
			if err := json.Unmarshal(raw, &obj); err == nil && obj.URL != "" {
				v = obj.URL
			}
		}
		if v = field.Norm(v); v != "" {
			out[k] = v
		}
	}
	return out
}

// itoa is strconv.Itoa, named for symmetry with the tceq package.
func itoa(n int) string { return strconv.Itoa(n) }
