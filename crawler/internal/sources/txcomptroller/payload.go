package txcomptroller

import (
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// Record is the emitted payload for one row of any Comptroller table.
//
// It is deliberately one shape for five tables. The tables share a subject —
// a local government granting an incentive to a named entity — but disagree on
// column names for the same concept, and a per-table struct would push that
// reconciliation onto every consumer. Fields absent from a given table are
// omitted; Raw always carries the row exactly as published, so nothing this
// mapping does not model is lost.
type Record struct {
	// Table is the register this row came from. It is the evidence
	// [ProjectTypeHint] leans on hardest, so it is a first-class field.
	Table TableName `json:"table"`
	// Dataset mirrors the envelope's dataset, for consumers reading payloads
	// out of a flat warehouse table.
	Dataset string `json:"dataset"`

	// NaturalKey is the identifier this record upserts on.
	NaturalKey []string `json:"natural_key"`
	// RecordNumber is the agreement or record identifier as published,
	// zero padding intact.
	RecordNumber string `json:"record_number,omitempty"`
	// PreviousRecordNumber links an amendment to what it amended, which is what
	// turns a set of rows into an agreement's history.
	PreviousRecordNumber string `json:"previous_record_number,omitempty"`

	// ProjectName is the reinvestment-zone name, or the entity or property
	// owner name where there is no zone. It is free text.
	ProjectName string `json:"project_name,omitempty"`
	// EntityName is the beneficiary: the company receiving the incentive.
	EntityName string `json:"entity_name,omitempty"`
	// GovernmentName and GovernmentType are the granting authority.
	GovernmentName string `json:"government_name,omitempty"`
	GovernmentType string `json:"government_type,omitempty"`
	// Counties are the counties the agreement affects. Chapter 380 publishes up
	// to six in separate columns; they are collapsed here.
	Counties []string `json:"counties,omitempty"`
	// AppraisalDistrict is the CAD that reported a Chapter 312 row.
	AppraisalDistrict string `json:"appraisal_district,omitempty"`
	// SchoolDistrict is the JETI counterparty.
	SchoolDistrict string `json:"school_district,omitempty"`

	// AgreementType is the register's own type code ("New", "zone-abatement").
	AgreementType string `json:"agreement_type,omitempty"`
	// Status is the agreement or zone status.
	Status string `json:"status,omitempty"`
	// ZoneAcreage is the reinvestment zone's reported size. It is a pointer
	// because zero acres and "not reported" are different facts, and acreage is
	// the field that makes a zone interesting.
	ZoneAcreage *float64 `json:"zone_acreage,omitempty"`
	// TotalAgreementAmount is the Chapter 380 headline value, where reported.
	TotalAgreementAmount *float64 `json:"total_agreement_amount,omitempty"`
	// BaseValue is the Chapter 312 base value of the abated property.
	BaseValue *float64 `json:"base_value,omitempty"`

	// CreatedDate is when the zone was created, where the register reports it
	// separately from its effective date.
	CreatedDate string `json:"created_date,omitempty"` // YYYY-MM-DD
	// EffectiveDate is when the zone or agreement takes effect. For a
	// reinvestment zone this is the early signal.
	EffectiveDate string `json:"effective_date,omitempty"`
	// ExpirationDate is when it ends. Chapter 380 uses 2078-12-31 as a
	// placeholder for "no set expiration" — see Table.Caveats.
	ExpirationDate string `json:"expiration_date,omitempty"`
	// SubmissionDate is when the filing reached the Comptroller.
	SubmissionDate string `json:"submission_date,omitempty"`
	// LastUpdated is the source's own change timestamp, where it publishes one.
	// This is the field incremental crawling keys off; `updatedAt` is not.
	LastUpdated string `json:"last_updated,omitempty"`

	// Scope and Summary are the Chapter 380 free-text fields. They are the
	// richest evidence about what a project actually is.
	Scope   string `json:"scope,omitempty"`
	Summary string `json:"summary,omitempty"`

	// ProjectTypeHint is derived from the filing venue and the free text. It is
	// a hint with its reasoning attached, never an assertion.
	ProjectTypeHint ProjectTypeHint `json:"project_type_hint"`
	// Coverage carries the register's known limits into the record.
	Coverage RecordCoverage `json:"coverage"`

	// Raw is the row exactly as published, keyed by the source's own column
	// names. Nothing above is lossy with this present.
	Raw map[string]string `json:"raw"`

	// SourceRow is the 1-based row within the export.
	SourceRow int `json:"source_row"`

	// ObservedAt is the source's own notion of when the fact became true. It is
	// unexported from JSON because it lives on the envelope.
	ObservedAt time.Time `json:"-"`
}

// RecordCoverage states what the register does and does not see.
type RecordCoverage struct {
	// Regime is the statutory programme.
	Regime string `json:"regime"`
	// EarlySignal is whether a new row here is plausibly news.
	EarlySignal bool `json:"early_signal"`
	// TypicalLag describes the observed delay between event and filing.
	TypicalLag string `json:"typical_lag"`
	// ExcludesDataCenters records the statutory carve-out.
	ExcludesDataCenters bool `json:"excludes_data_centers"`
	// SelfReported is true throughout: every value in these registers is
	// supplied by the local government or appraisal district, not verified.
	SelfReported bool `json:"self_reported"`
	// Limits are the human-readable caveats.
	Limits []string `json:"limits"`
}

// Column aliases. The same concept has different names in the CSV mirrors
// (human labels) and the JSON API (snake_case), and the two are interleaved
// within a single Chapter 380 export. Each list is tried in order and the first
// present, non-blank value wins.
var (
	colsRecordNumber = []string{"Record ID", "Agreement Number", "id", "agmt_nr"}
	colsPrevRecord   = []string{
		"Previous Record ID", "Previous agreement number", "Previous Record ID Linked to this New Record ID",
		"New Record ID Linked to Older Record ID", "prev_appl_gen_id", "prev_agmt_nr",
	}
	colsProjectName = []string{"Reinvestment Zone Name", "abat_zone_nm", "Entity Name", "entity_nm"}
	colsEntityName  = []string{
		"Entity Name", "entity_nm", "Property Owner(s) Name", "Property Owner Name",
		"prop_ownr_nm", "Applicant", "applicant", "ent_assumed_nm",
	}
	colsGovernmentName = []string{"Local Government Name", "Lead Taxing Unit Name", "govt_name"}
	colsGovernmentType = []string{"Government Type", "Local Government Type", "govt_type"}
	colsCAD            = []string{"CAD Name", "CAD Name (Reporting Entity)", "locl_gov_nm"}
	colsSchoolDistrict = []string{"School District", "school_district"}
	colsAgreementType  = []string{"Agreement Type", "agmt_type", "Zone Type", "zone_ty_cd"}
	colsStatus         = []string{"Zone Status", "Agreement status", "Abatement Status", "zone_sta_cd", "abat_sta_cd"}
	colsAcreage        = []string{"Zone Acreage", "zone_acre_sze_nr"}
	colsTotalAmount    = []string{"totl_agmt_am"}
	colsBaseValue      = []string{"Base Value of Abated Property", "Base Value", "prop_val_am"}
	colsCreatedDate    = []string{"Zone Created Date", "zone_create_dt"}
	colsEffectiveDate  = []string{"Zone Effective Date", "Effective Date", "zone_eff_dt", "eff_dt"}
	colsExpirationDate = []string{
		"Zone Expiration Date", "Expiration Date", "Abatement Expiration Date",
		"zone_xpir_dt", "xpir_dt", "abat_xpir_dt",
	}
	colsSubmissionDate = []string{"Submission Date", "submt_dt"}
	colsLastUpdated    = []string{"lst_upd_ts"}
	colsScope          = []string{"Focus/Scope of agreement", "agmt_scope", "scope_note"}
	colsSummary        = []string{"Summary of Agreement", "agmt_smry", "term_expr_tx"}
	colsCounty         = []string{
		"County affected by agreement", "County affected by agreement (2)",
		"County affected by agreement (3)", "County affected by agreement (4)",
		"County affected by agreement (5)", "County affected by agreement (6)",
		"cnty1_nm", "cnty2_nm", "cnty3_nm", "cnty4_nm", "cnty5_nm", "cnty6_nm",
	}
)

// buildRecord maps one row into a [Record].
func buildRecord(t Table, row map[string]string, header []string, index int) Record {
	get := func(names []string) string {
		for _, n := range names {
			if v := field.Norm(row[n]); v != "" {
				return v
			}
		}
		return ""
	}

	rec := Record{
		Table:                t.Name,
		Dataset:              t.Dataset,
		RecordNumber:         get(colsRecordNumber),
		PreviousRecordNumber: get(colsPrevRecord),
		ProjectName:          get(colsProjectName),
		EntityName:           get(colsEntityName),
		GovernmentName:       get(colsGovernmentName),
		GovernmentType:       get(colsGovernmentType),
		AppraisalDistrict:    get(colsCAD),
		SchoolDistrict:       get(colsSchoolDistrict),
		AgreementType:        get(colsAgreementType),
		Status:               get(colsStatus),
		Scope:                get(colsScope),
		Summary:              get(colsSummary),
		SourceRow:            index + 1,
		Raw:                  normaliseRaw(row, header),
		Coverage: RecordCoverage{
			Regime:              t.Description,
			EarlySignal:         t.EarlySignal,
			TypicalLag:          t.TypicalLag,
			ExcludesDataCenters: t.ExcludesDataCenters,
			SelfReported:        true,
			Limits:              t.Caveats,
		},
	}

	rec.Counties = counties(row)
	rec.ZoneAcreage = numeric(get(colsAcreage))
	rec.TotalAgreementAmount = numeric(get(colsTotalAmount))
	rec.BaseValue = numeric(get(colsBaseValue))

	created := firstDate(t, row, colsCreatedDate)
	effective := firstDate(t, row, colsEffectiveDate)
	expiration := firstDate(t, row, colsExpirationDate)
	submission := firstDate(t, row, colsSubmissionDate)
	lastUpdated := firstDate(t, row, colsLastUpdated)

	rec.CreatedDate = isoDate(created)
	rec.EffectiveDate = isoDate(effective)
	rec.ExpirationDate = isoDate(expiration)
	rec.SubmissionDate = isoDate(submission)
	rec.LastUpdated = isoDateTime(lastUpdated)

	// ObservedAt is when the fact became true at the source, not when we
	// fetched it. Prefer the zone's creation or effective date — the event —
	// over the submission date, which is administrative.
	for _, cand := range []time.Time{created, effective, submission, lastUpdated} {
		if !cand.IsZero() {
			rec.ObservedAt = cand
			break
		}
	}

	rec.ProjectTypeHint = DeriveProjectTypeHint(t.Name,
		strings.TrimSpace(rec.ProjectName+" "+rec.EntityName),
		strings.TrimSpace(rec.Scope+" "+rec.Summary+" "+rec.AgreementType))

	rec.NaturalKey = naturalKey(t, row, rec)
	return rec
}

// naturalKey builds the upsert key. The table's declared key columns come
// first; where they are blank — which happens on a malformed export — the row
// falls back to a composite of the fields that do identify it, so a record is
// never keyed on the empty string and collapsed with every other broken row.
func naturalKey(t Table, row map[string]string, rec Record) []string {
	var parts []string
	for _, col := range t.KeyColumns {
		if v := field.Norm(row[col]); v != "" {
			parts = append(parts, v)
		}
	}
	if len(parts) == 0 && rec.RecordNumber != "" {
		parts = append(parts, rec.RecordNumber)
	}
	if len(parts) == 0 {
		parts = []string{rec.GovernmentName, rec.ProjectName, rec.EntityName, rec.EffectiveDate}
	}
	// Namespace by table so two registers cannot collide on a shared number.
	return append([]string{string(t.Name)}, parts...)
}

// counties collects the up-to-six county columns into one list, de-duplicated
// and in column order.
func counties(row map[string]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, col := range colsCounty {
		v := field.Norm(row[col])
		if v == "" || seen[strings.ToLower(v)] {
			continue
		}
		seen[strings.ToLower(v)] = true
		out = append(out, v)
	}
	return out
}

// numeric parses a money or measurement cell, returning nil for a blank so that
// "not reported" stays distinguishable from zero.
func numeric(v string) *float64 {
	if field.Empty(v) {
		return nil
	}
	f, err := field.Float(v)
	if err != nil {
		return nil
	}
	return &f
}

// firstDate returns the first parseable date among the candidate columns.
func firstDate(t Table, row map[string]string, cols []string) time.Time {
	for _, col := range cols {
		if v := field.Norm(row[col]); v != "" {
			if parsed := asDate(t, col, v); !parsed.IsZero() {
				return parsed
			}
		}
	}
	return time.Time{}
}

func isoDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02")
}

func isoDateTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// normaliseRaw copies the row, dropping blank cells and any database-reload
// artifact. Carrying `updatedAt` into a payload would put a value that changes
// nightly for every row into the content hash, so every record would look
// changed on every crawl.
func normaliseRaw(row map[string]string, header []string) map[string]string {
	out := make(map[string]string, len(row))
	keep := func(k, v string) {
		if v == "" || IsForbiddenCheckpointField(k) {
			return
		}
		out[k] = v
	}
	if len(header) > 0 {
		for _, k := range header {
			keep(k, field.Norm(row[k]))
		}
	}
	for k, v := range row {
		if _, done := out[k]; done {
			continue
		}
		keep(k, field.Norm(v))
	}
	return out
}
