package txcomptroller

import (
	"fmt"
	"slices"
	"strings"
)

// Source is the registry name of the Texas Comptroller crawler.
const Source = "txcomptroller"

// SchemaVersion is the version of the emitted payload shapes.
const SchemaVersion = 1

// DefaultAPIBase is the Comptroller open-data API root, verified live on
// 2026-08-05. Every table hangs off /tables/{name} and speaks the DataTables
// server-side protocol; see [Query].
const DefaultAPIBase = "https://api.comptroller.texas.gov/open-data/v1"

// DefaultCSVBase is the object store the API's own downloadLink points at.
// A full pull reads these rather than paging the API: they are one request,
// they carry ETag and Last-Modified so a conditional fetch is a 304, and they
// are the only representation for tables whose API projection omits columns.
const DefaultCSVBase = "https://assets.comptroller.texas.gov/open-data-files"

// TableName identifies one Comptroller table.
type TableName string

// The four tables in scope, plus the post-abatement valuation table that exists
// live but is absent from the original specification.
const (
	// TableCh380 is the Chapter 380/381 local development agreement register.
	// 43 CSV columns, ~4,300 rows, and the only table carrying `lst_upd_ts`.
	TableCh380 TableName = "ch380"

	// TableReinvestmentZone is the Chapter 312 reinvestment-zone register —
	// the earliest structured signal in the system. Prioritise it.
	TableReinvestmentZone TableName = "ch312-abatement-zone"

	// TableAbatement is the Chapter 312 abatement agreement register. It is
	// NOT an early signal: the filing lag is measured in years. Ingest for
	// history and read [Table.EarlySignal] before treating a row as news.
	TableAbatement TableName = "ch312-abatement"

	// TableAbatementReport is the post-abatement property valuation register.
	// It is not in docs/SOURCES.md but is published alongside the others and
	// is the only source of realised (rather than promised) valuations.
	TableAbatementReport TableName = "ch312-abatement-report"

	// TableJETI is the Jobs, Energy, Technology and Innovation Act register.
	// Statutorily excludes data centers, which is what makes its presence
	// evidence about project type.
	TableJETI TableName = "jeti"
)

// Table describes one Comptroller table: how to reach it, what identifies a
// row, what its change column is, and what its presence implies about a project.
type Table struct {
	// Name is the API path segment and the CSV file stem.
	Name TableName
	// Dataset is the record dataset name.
	Dataset string
	// Description is a one-line human summary.
	Description string

	// CSVFiles are the mirror file stems, in preference order. The first is the
	// canonical export; a "-detail" sibling, where one exists, carries strictly
	// more columns and is preferred for a full pull.
	CSVFiles []string
	// HasCSVMirror is false for tables whose advertised downloadLink is not
	// actually served. JETI's is published in the API response but returns
	// AccessDenied, so JETI must be pulled through the API.
	HasCSVMirror bool

	// APIColumns are the field names the JSON API accepts and returns. They are
	// snake_case and differ from the CSV headers, which are human labels.
	APIColumns []string

	// KeyColumns are the CSV headers whose values form the natural key.
	KeyColumns []string
	// ChangeColumn is the CSV header holding the source's own last-change time.
	// Checkpointing reads this and nothing else; see [Checkpoint].
	ChangeColumn string
	// SequenceColumn is the CSV header holding a monotonically increasing
	// record number, used as a secondary checkpoint so a row whose change time
	// is blank is still detectable as new.
	SequenceColumn string
	// DateColumns are CSV headers holding dates, with the layout they use.
	// The tables disagree: Chapter 380 writes 2006-01-02 and the Chapter 312
	// family writes 01/02/2006, in the same database.
	DateLayouts map[string]string

	// EarlySignal is true when a filing here typically precedes construction by
	// enough to be actionable. It is false for lagging registers.
	EarlySignal bool
	// TypicalLag describes the observed delay between the underlying event and
	// its appearance here.
	TypicalLag string
	// ExcludesDataCenters records the statutory carve-out that makes venue
	// evidence about project type.
	ExcludesDataCenters bool
	// Caveats are the coverage limits carried into every emitted record.
	Caveats []string
}

// tables is the verified registry. Column names come from live responses and
// live CSV headers captured on 2026-08-05, not from documentation.
var tables = map[TableName]Table{
	TableCh380: {
		Name:         TableCh380,
		Dataset:      "ch380_agreements",
		Description:  "Chapter 380/381 local development agreements",
		CSVFiles:     []string{"ch380"},
		HasCSVMirror: true,
		APIColumns: []string{
			"agmt_nr", "govt_name", "govt_type", "agmt_type", "entity_nm",
			"eff_dt", "xpir_dt", "prev_agmt_nr", "lst_upd_ts", "totl_agmt_am",
		},
		KeyColumns:     []string{"Agreement Number"},
		ChangeColumn:   "lst_upd_ts",
		SequenceColumn: "Agreement Number",
		DateLayouts: map[string]string{
			"Effective Date":  "2006-01-02",
			"Expiration Date": "2006-01-02",
			"lst_upd_ts":      "2006-01-02 15:04:05",
		},
		EarlySignal: true,
		TypicalLag:  "weeks to months; reporting is required within 14 days of execution",
		Caveats: []string{
			"Only agreements active as of 2021-09-01, or entered, amended or renewed since, are required to be reported.",
			"All values are self-reported by the local government, not verified by the Comptroller.",
			"Agreements with no set expiration are published with the placeholder date 2078-12-31.",
		},
	},
	TableReinvestmentZone: {
		Name:         TableReinvestmentZone,
		Dataset:      "ch312_reinvestment_zones",
		Description:  "Chapter 312 reinvestment zones — the earliest structured signal",
		CSVFiles:     []string{"ch312-abatement-zone-detail", "ch312-abatement-zone"},
		HasCSVMirror: true,
		APIColumns: []string{
			"id", "prev_appl_gen_id", "contact_id", "agmt_type", "govt_name", "govt_type",
			"locl_gov_nm", "abat_zone_nm", "zone_sta_cd", "zone_create_dt", "zone_eff_dt",
			"zone_xpir_dt", "zone_acre_sze_nr", "zone_create_by", "zone_ty_cd",
			"prop_ty_cd", "submt_dt",
		},
		KeyColumns:     []string{"Record ID"},
		ChangeColumn:   "Submission Date",
		SequenceColumn: "Record ID",
		DateLayouts: map[string]string{
			"Zone Created Date":    "01/02/2006",
			"Zone Effective Date":  "01/02/2006",
			"Zone Expiration Date": "01/02/2006",
			"Submission Date":      "01/02/2006",
		},
		EarlySignal: true,
		TypicalLag:  "days to weeks; zone creation precedes the abatement agreement by months",
		Caveats: []string{
			"A zone is an enabling step, not a commitment: not every zone produces an agreement.",
			"Acreage and boundaries are self-reported by the appraisal district.",
			"The zone name is the only project identifier and is free text.",
		},
	},
	TableAbatement: {
		Name:         TableAbatement,
		Dataset:      "ch312_abatements",
		Description:  "Chapter 312 tax abatement agreements (lagging; ingest for history)",
		CSVFiles:     []string{"ch312-abatement"},
		HasCSVMirror: true,
		APIColumns: []string{
			"id", "prev_appl_gen_id", "contact_id", "agmt_type", "govt_name", "govt_type",
			"locl_gov_nm", "abat_zone_nm", "prop_ownr_nm", "abat_sta_cd",
			"empm_crea_cd", "prop_ty_cd", "prop_val_am", "submt_dt",
		},
		KeyColumns:     []string{"Record ID"},
		ChangeColumn:   "Submission Date",
		SequenceColumn: "Record ID",
		DateLayouts:    map[string]string{"Submission Date": "01/02/2006"},
		EarlySignal:    false,
		TypicalLag:     "median 3.7 to 4.6 years between agreement and filing",
		Caveats: []string{
			"NOT an early signal: the median filing lag is measured in years.",
			"Ingest for history and back-testing; do not treat a new row as a new project.",
			"The live CSV export carries 12 columns and no NAICS code, so industry must be inferred.",
		},
	},
	TableAbatementReport: {
		Name:         TableAbatementReport,
		Dataset:      "ch312_post_abatement_valuations",
		Description:  "Chapter 312 post-abatement property valuations",
		CSVFiles:     []string{"ch312-abatement-report"},
		HasCSVMirror: true,
		APIColumns: []string{
			"id", "prev_appl_gen_id", "contact_id", "agmt_type", "govt_name", "govt_type",
			"locl_gov_nm", "abat_zone_nm", "prop_ownr_nm", "abat_xpir_dt", "rpt_yr", "submt_dt",
		},
		KeyColumns:     []string{"Record ID"},
		ChangeColumn:   "Submission Date",
		SequenceColumn: "Record ID",
		DateLayouts: map[string]string{
			"Abatement Expiration Date": "01/02/2006",
			"Submission Date":           "01/02/2006",
		},
		EarlySignal: false,
		TypicalLag:  "reported for three successive years after an abatement expires",
		Caveats: []string{
			"Retrospective by construction: it reports what an abated property was worth after the fact.",
			"Not present in docs/SOURCES.md; discovered live on 2026-08-05.",
		},
	},
	TableJETI: {
		Name:        TableJETI,
		Dataset:     "jeti_agreements",
		Description: "Jobs, Energy, Technology and Innovation Act (HB5) agreements",
		CSVFiles:    []string{"jeti"},
		// The API advertises a downloadLink for JETI, but the object returns
		// AccessDenied. Verified 2026-08-05. JETI is API-only.
		HasCSVMirror: false,
		// fil_nm is deliberately absent. The API advertises it in its own
		// altFieldNames map ("Downloadable Application") but rejects it as a
		// queryable column with HTTP 400 "field name(s) ... do not exist in the
		// table". Verified live 2026-08-06 — the API contradicts its own
		// metadata, so trust the query, not the advertisement.
		APIColumns: []string{"id", "school_district_id", "school_district", "applicant"},
		KeyColumns: []string{"id"},
		// JETI's API projection exposes no change column at all; the register is
		// small enough (38 rows) that a full pull is cheaper than an incremental.
		ChangeColumn:        "",
		SequenceColumn:      "id",
		EarlySignal:         true,
		TypicalLag:          "application posting is required by statute, so filings appear before agreements execute",
		ExcludesDataCenters: true,
		Caveats: []string{
			"JETI statutorily excludes data centers; it covers dispatchable generation, advanced manufacturing and critical infrastructure.",
			"A JETI filing is therefore evidence a project IS NOT a data center.",
			"No CSV mirror: the advertised download link returns AccessDenied, so this table is API-only.",
			"No change column is exposed, so every crawl is a full pull.",
		},
	},
}

// TableOrder is the crawl order: earliest signals first, so a run that is cut
// short by a Lambda deadline has still fetched the tables that matter most.
var TableOrder = []TableName{
	TableReinvestmentZone,
	TableCh380,
	TableJETI,
	TableAbatement,
	TableAbatementReport,
}

// Tables returns the registry in crawl order. The returned slice is a fresh
// copy; the [Table] values themselves are read-only.
func Tables() []Table {
	out := make([]Table, 0, len(TableOrder))
	for _, n := range TableOrder {
		out = append(out, tables[n])
	}
	return out
}

// Lookup returns the table registered under name.
func Lookup(name TableName) (Table, bool) {
	t, ok := tables[TableName(strings.ToLower(strings.TrimSpace(string(name))))]
	return t, ok
}

// MustLookup returns the table registered under name and panics if there is
// none. Use it only for package-level constants.
func MustLookup(name TableName) Table {
	t, ok := Lookup(name)
	if !ok {
		panic("txcomptroller: unknown table " + string(name))
	}
	return t
}

// APIURL returns the JSON endpoint for the table under the given API base.
func (t Table) APIURL(base string) string {
	return strings.TrimSuffix(base, "/") + "/tables/" + string(t.Name)
}

// CSVURLs returns the mirror URLs in preference order under the given CSV base.
// It is empty when the table has no working mirror.
func (t Table) CSVURLs(base string) []string {
	if !t.HasCSVMirror {
		return nil
	}
	base = strings.TrimSuffix(base, "/")
	out := make([]string, 0, len(t.CSVFiles))
	for _, f := range t.CSVFiles {
		out = append(out, base+"/"+f+".csv")
	}
	return out
}

// PreferredCSVURL returns the mirror a full pull should read, or "" if the
// table has none. Where a "-detail" export exists it wins: for reinvestment
// zones the plain export omits Zone Created Date, Property Type and Zone Type,
// and Zone Created Date is the field the early-signal claim rests on.
func (t Table) PreferredCSVURL(base string) string {
	urls := t.CSVURLs(base)
	if len(urls) == 0 {
		return ""
	}
	return urls[0]
}

// String renders the table name.
func (t Table) String() string { return string(t.Name) }

// Validate reports whether the registry entry is internally consistent. It runs
// in a test rather than at init so that a bad entry fails a build, not a
// production Lambda cold start.
func (t Table) Validate() error {
	switch {
	case t.Name == "":
		return fmt.Errorf("table has no name")
	case t.Dataset == "":
		return fmt.Errorf("table %s has no dataset", t.Name)
	case len(t.KeyColumns) == 0:
		return fmt.Errorf("table %s has no key columns", t.Name)
	case t.SequenceColumn == "":
		return fmt.Errorf("table %s has no sequence column", t.Name)
	case t.HasCSVMirror && len(t.CSVFiles) == 0:
		return fmt.Errorf("table %s claims a CSV mirror but names no files", t.Name)
	case len(t.APIColumns) == 0:
		return fmt.Errorf("table %s has no API columns", t.Name)
	}
	for _, f := range ForbiddenCheckpointFields {
		if strings.EqualFold(t.ChangeColumn, f) {
			return fmt.Errorf("table %s checkpoints on %q, which is a database-reload artifact", t.Name, f)
		}
		if slices.Contains(t.APIColumns, f) {
			return fmt.Errorf("table %s requests %q as an API column; it must not be projected", t.Name, f)
		}
	}
	return nil
}
