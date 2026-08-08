package ercot

import (
	"time"
)

// EditionInfo identifies the publication a record came from. It is embedded in
// every payload so a record can be traced to an edition without joining back to
// the envelope.
type EditionInfo struct {
	// DocID is ERCOT's archive document identifier.
	DocID string `json:"doc_id,omitempty"`
	// Period is the report's calendar month, YYYY-MM. This — not PublishDate —
	// is the ordering key across the archive; see [Period].
	Period string `json:"period"`
	// PublishDate is ERCOT's publication timestamp.
	PublishDate time.Time `json:"publish_date"`
	// FriendlyName is the report name, e.g. "GIS_Report_July2026".
	FriendlyName string `json:"friendly_name,omitempty"`
	// Revision is the correction marker when this edition superseded an earlier
	// publication of the same period.
	Revision string `json:"revision,omitempty"`
	// Layout names the workbook generation the row was read from: "modern" for
	// the split Large/Small Gen sheets, "legacy" for the single pre-2019
	// "Project Details" sheet.
	Layout string `json:"layout,omitempty"`
	// Sheet is the worksheet the row came from.
	Sheet string `json:"sheet,omitempty"`
	// RowNumber is the 1-based worksheet row, for tracing a value back to the
	// published workbook.
	RowNumber int `json:"row_number,omitempty"`
}

// Milestones are the GIM interconnection process dates.
//
// Every field is a zero time when the milestone has not been reached OR when
// ERCOT recorded the 1-1-1900 legacy sentinel. The two are deliberately not
// distinguished here: the sentinel means "an actual date is not available", by
// ERCOT's own note, which is the same information as a blank.
//
// A project split produces children that do NOT inherit these dates, so a
// blank history on a row whose INR carries a split suffix is not evidence the
// project is new. See [ProjectRecord.SplitSuffix].
type Milestones struct {
	// SiteControlProofApproved is when ERCOT approved the developer's proof of
	// site control. Absent from the pre-2019 layout.
	SiteControlProofApproved time.Time `json:"site_control_proof_approved,omitempty"`
	// ScreeningStudyStarted is when the screening study began.
	ScreeningStudyStarted time.Time `json:"screening_study_started,omitempty"`
	// ScreeningStudyComplete is when the screening study finished.
	ScreeningStudyComplete time.Time `json:"screening_study_complete,omitempty"`
	// FISRequested is when a Full Interconnection Study was requested. Only
	// projects that have reached this point appear in the report at all.
	FISRequested time.Time `json:"fis_requested,omitempty"`
	// FISApproved is when the Full Interconnection Study was approved.
	FISApproved time.Time `json:"fis_approved,omitempty"`
	// IASigned is when the Interconnection Agreement was signed — the strongest
	// in-report reality signal, and the boundary between "under study" and
	// "committed".
	IASigned time.Time `json:"ia_signed,omitempty"`
	// ConstructionStart is when physical on-site work of a significant nature
	// began, per ERCOT's own definition (excavation or foundation pours, with
	// major equipment on site or under a binding contract).
	ConstructionStart time.Time `json:"construction_start,omitempty"`
	// ConstructionEnd is when all plant systems were ready for commissioning.
	ConstructionEnd time.Time `json:"construction_end,omitempty"`
	// ApprovedForEnergization is when ERCOT approved energization.
	ApprovedForEnergization time.Time `json:"approved_for_energization,omitempty"`
	// ApprovedForSync is when ERCOT approved synchronisation to the grid.
	ApprovedForSync time.Time `json:"approved_for_synchronization,omitempty"`
	// ModelReadyDate is a small-generator-only milestone.
	ModelReadyDate time.Time `json:"model_ready_date,omitempty"`
}

// PlanningGuide records the three Planning Guide compliance columns. Each is a
// date when the requirement was met and zero otherwise.
type PlanningGuide struct {
	// Section69Part1 is "Meets Planning Guide Section 6.9(1) Requirements for
	// Inclusion in Planning Models".
	Section69Part1 time.Time `json:"section_6_9_1,omitempty"`
	// Section69All is "Meets All Planning Guide Section 6.9 Requirements for
	// Inclusion in Planning Models". The pre-2019 layout spells it without
	// "All".
	Section69All time.Time `json:"section_6_9_all,omitempty"`
	// QSASection59 is "Meets Planning Guide QSA (Section 5.9) Prerequisites".
	QSASection59 time.Time `json:"qsa_section_5_9,omitempty"`
}

// Permits groups the three tri-state permit columns. See [Permit].
type Permits struct {
	// Air is the air-quality permit (in Texas, a TCEQ New Source Review permit).
	Air Permit `json:"air"`
	// GHG is the greenhouse-gas permit.
	GHG Permit `json:"ghg"`
	// Water is proof of water availability.
	Water Permit `json:"water"`
}

// ProjectRecord is one interconnection project as published in one edition.
// It is the payload of a gis_large_gen or gis_small_gen record.
//
// The natural key is (INR, edition period): the dataset is a monthly time
// series, so the same INR appears once per edition and the history is the
// point.
type ProjectRecord struct {
	// INR is the interconnection request number, the project's identity.
	INR string `json:"inr"`
	// BaseINR is the INR without its project-split suffix.
	BaseINR string `json:"base_inr,omitempty"`
	// SplitSuffix is the trailing letter marking a project split, or "".
	//
	// ERCOT's own note: "A developer may split a project into two or more
	// additional projects with different INR numbers... the new projects do not
	// inherit certain milestone dates entered for the original project. As a
	// result, dates may be blank even though the milestones have been met."
	// The suffix is reported so a consumer can discount an empty milestone
	// history; the rows are never merged, because ERCOT publishes no lineage
	// and inventing one would be a guess presented as a fact.
	SplitSuffix string `json:"split_suffix,omitempty"`

	// ProjectName is the developer's name for the project. It is not stable:
	// renames are a real month-over-month change class.
	ProjectName string `json:"project_name,omitempty"`
	// InterconnectingEntity is the legal entity requesting interconnection —
	// the join key into the corporate-ownership graph.
	InterconnectingEntity string `json:"interconnecting_entity,omitempty"`
	// County is the Texas county. With POI it is the only geographic handle in
	// the report: ERCOT publishes no coordinates.
	County string `json:"county,omitempty"`
	// CDRReportingZone is the Capacity, Demand and Reserves zone (WEST, NORTH,
	// SOUTH, HOUSTON, PANHANDLE).
	CDRReportingZone string `json:"cdr_reporting_zone,omitempty"`

	// StudyPhase is the GIM (pre-2019: GINR) study phase. It takes only six
	// distinct values in the live data and is the cleanest categorical for
	// stage inference.
	StudyPhase string `json:"study_phase,omitempty"`

	// ProjectedCOD is the projected commercial operation date, zero when
	// absent or recorded as the 1-1-1900 sentinel.
	ProjectedCOD time.Time `json:"projected_cod,omitempty"`

	// Fuel and Technology are the raw ERCOT codes, retained because Class is a
	// derived interpretation and the codes are the published fact.
	Fuel string `json:"fuel,omitempty"`
	// Technology is the prime-mover code: BA (battery), PV, WT, CC, GT, IC, ST,
	// OT. It is the column that identifies storage; see [Classify].
	Technology string `json:"technology,omitempty"`
	// Class is the resolved technology. Fuel="OTH" with Technology="BA" is a
	// battery, not "other"; see [Classify].
	Class GenerationClass `json:"class"`

	// CapacityMW is the interconnection capacity.
	//
	// Zero and negative are real values, never errors. ERCOT reports repowering
	// projects as a NET CHANGE against the original capacity, and for projects
	// with self-serve load the figure is the maximum net MW available to the
	// grid — so a co-located data centre shows up as a REDUCED MW number rather
	// than as any kind of load record.
	CapacityMW float64 `json:"capacity_mw"`
	// CapacityStated reports whether the cell held a value at all, so a genuine
	// 0 is distinguishable from a blank.
	CapacityStated bool `json:"capacity_stated"`

	// POI is the parsed point of interconnection. POI.Raw is always populated.
	POI POI `json:"poi"`

	// Milestones are the GIM interconnection process dates.
	Milestones Milestones `json:"milestones"`
	// PlanningGuide holds the three Planning Guide compliance columns.
	PlanningGuide PlanningGuide `json:"planning_guide"`
	// Permits holds the three tri-state permit columns.
	Permits Permits `json:"permits"`

	// EconomicStudyRequired is the "Economic Study Required" column, absent
	// from the pre-2019 layout.
	EconomicStudyRequired string `json:"economic_study_required,omitempty"`
	// FinancialSecurityAndNTP is "Financial Security and Notice to Proceed
	// Provided" (large gen) or "Financial Security Required to fund Dist.
	// Upgrades" (small gen).
	FinancialSecurityAndNTP string `json:"financial_security_and_ntp,omitempty"`
	// ChangeIndicators is ERCOT's own "Change indicators" column, listing which
	// fields it believes changed since the previous report. It is recorded but
	// NOT trusted as the change feed: it is a free-text abbreviation list, and
	// the diff engine derives changes from the data itself.
	ChangeIndicators string `json:"change_indicators,omitempty"`
	// Comment is ERCOT's free-text note on the row. Absent from the pre-2019
	// layout.
	Comment string `json:"comment,omitempty"`

	// Edition identifies the publication this row came from.
	Edition EditionInfo `json:"edition"`
}

// StatusRecord is a row of the Inactive, Cancellation or Commissioning update
// sheets. Those three share a shape: an INR, a name, a fuel word, a county, one
// date and a megawatt figure.
type StatusRecord struct {
	// INR is the interconnection request number, the project's identity.
	INR string `json:"inr"`
	// BaseINR is the INR without its project-split suffix.
	BaseINR string `json:"base_inr,omitempty"`
	// SplitSuffix is the trailing letter marking a project split, or "".
	SplitSuffix string `json:"split_suffix,omitempty"`

	// ProjectName is the developer's name for the project.
	ProjectName string `json:"project_name,omitempty"`
	// County is the Texas county.
	County string `json:"county,omitempty"`
	// SizeCategory is "Large" or "Small"; absent from the pre-2019 layout.
	SizeCategory string `json:"size_category,omitempty"`
	// Fuel is the spelled-out fuel word these sheets use ("Battery Storage",
	// "Solar"), not the coded value the project sheets use.
	Fuel string `json:"fuel,omitempty"`
	// Class is the resolved technology, derived from Fuel by
	// [ClassifyFuelText] since these sheets carry no Technology column.
	Class GenerationClass `json:"class"`

	// Category is the Commissioning sheet's "Commissioning Category".
	Category string `json:"category,omitempty"`
	// EventDate is the sheet's single date column: Inactive Date, Cancel Date
	// or Approval Date.
	EventDate time.Time `json:"event_date,omitempty"`
	// EventKind names which of those the date is.
	EventKind string `json:"event_kind"`

	// CapacityMW is the sheet's "MW **" column. Zero and negative are real
	// values, for the same repowering reason as [ProjectRecord.CapacityMW].
	CapacityMW float64 `json:"capacity_mw"`
	// CapacityStated distinguishes a genuine 0 from a blank cell.
	CapacityStated bool `json:"capacity_stated"`

	// Edition identifies the publication this row came from.
	Edition EditionInfo `json:"edition"`
}

// Event kinds for [StatusRecord.EventKind].
const (
	EventInactive      = "inactive"
	EventCancelled     = "cancelled"
	EventCommissioning = "commissioning"
)

// Workbook layout generations for [EditionInfo.Layout].
const (
	// LayoutModern is the current workbook: separate Large Gen and Small Gen
	// sheets, Inactive Projects, Cancellation Update, Commissioning Update.
	LayoutModern = "modern"
	// LayoutLegacy is the pre-2019 workbook: a single "Project Details" sheet,
	// no small-gen split, no Inactive sheet, "GINR Study Phase".
	LayoutLegacy = "legacy"
)
