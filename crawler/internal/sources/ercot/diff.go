package ercot

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ChangeClass categorises what a field change means.
//
// The five classes docs/SOURCES.md names are the primary vocabulary. Three more
// exist because the Large Gen sheet has 31 columns and roughly twenty of them
// move month to month: forcing "the air permit was obtained" and "the county
// was corrected" into the same bucket as a COD slip would throw away the signal
// the classes exist to carry.
type ChangeClass string

const (
	// ClassAppeared: the INR is in the newer edition and not the older one.
	ClassAppeared ChangeClass = "appeared"
	// ClassVanished: the INR was in the older edition and is not in the newer.
	// It usually means withdrawn, cancelled or moved to Inactive — cross-check
	// gis_cancellation and gis_inactive for which.
	ClassVanished ChangeClass = "vanished"
	// ClassStatusAdvance: the GIM study phase changed.
	ClassStatusAdvance ChangeClass = "status_advance"
	// ClassCODSlip: the projected commercial operation date moved LATER. The
	// headline risk signal, and repeated slippage is itself signal — see
	// [SummarizeCODSlips].
	ClassCODSlip ChangeClass = "cod_slip"
	// ClassCODPullIn: the projected COD moved EARLIER. Rare and worth
	// distinguishing; collapsing it into cod_slip would corrupt any cumulative
	// slip figure.
	ClassCODPullIn ChangeClass = "cod_pull_in"
	// ClassCapacityRevision: the megawatt figure changed. Zero and negative are
	// legitimate values, so this fires on any numeric difference.
	ClassCapacityRevision ChangeClass = "capacity_revision"
	// ClassMilestoneReached: a milestone, planning-guide or permit date went
	// from empty to a date.
	ClassMilestoneReached ChangeClass = "milestone_reached"
	// ClassFieldChange is any other field difference.
	ClassFieldChange ChangeClass = "field_change"
)

// existenceField is the pseudo-field name carried by appeared and vanished
// records, which describe the row rather than one of its columns. It keeps the
// natural key shape uniform across every change record.
const existenceField = "_existence"

// ChangeRecord is one field-level difference between two consecutive editions.
// It is the payload of a gis_change record.
//
// The natural key is (INR, field, from period, to period), so re-running a diff
// produces identical RecordIDs and the store upserts rather than duplicating.
type ChangeRecord struct {
	// RecordType is the self-describing tag from docs/SOURCES.md.
	RecordType string `json:"record_type"`

	// INR is the project whose value changed.
	INR string `json:"inr"`
	// BaseINR is the INR without its project-split suffix.
	BaseINR string `json:"base_inr,omitempty"`
	// SplitSuffix is the trailing letter marking a project split, or "".
	SplitSuffix string `json:"split_suffix,omitempty"`

	// Field is the machine name of the changed field, or [existenceField] for
	// an appeared/vanished record.
	Field string `json:"field"`
	// Label is the published column heading the field came from.
	Label string `json:"label,omitempty"`
	// OldValue and NewValue are the rendered values on each side. Empty means
	// the field was blank, which for a permit column is itself a statement —
	// see [Permit].
	OldValue string `json:"old_value"`
	// NewValue is the value in the newer edition. See OldValue.
	NewValue string `json:"new_value"`

	// Class categorises what the change means. See [ChangeClass].
	Class ChangeClass `json:"class"`

	// FromPeriod is the older edition's calendar month, YYYY-MM.
	FromPeriod string `json:"from_period"`
	// ToPeriod is the newer edition's calendar month, YYYY-MM.
	ToPeriod string `json:"to_period"`
	// FromPublishDate is the older edition's publication timestamp.
	FromPublishDate time.Time `json:"from_publish_date"`
	// ToPublishDate is the newer edition's publication timestamp. It is the
	// envelope's ObservedAt.
	ToPublishDate time.Time `json:"to_publish_date"`

	// SlipDays is the signed day delta for a projected-COD change: positive for
	// a slip, negative for a pull-in, 0 for every other field. Summing it per
	// INR gives cumulative slippage; counting the cod_slip rows gives the slip
	// count. Both are therefore derivable from the record stream alone.
	SlipDays int `json:"slip_days,omitempty"`

	// Dataset names the sheet the change was observed on, because a project can
	// move between the large- and small-generator sheets.
	Dataset string `json:"dataset"`

	// Context carries a few attributes of the project as of the newer edition
	// (the older one for a vanished record) so a change is readable without a
	// join back to the snapshot.
	ProjectName string `json:"project_name,omitempty"`
	// County is the project's Texas county.
	County string `json:"county,omitempty"`
	// GenClass is the project's resolved technology.
	GenClass GenerationClass `json:"generation_class,omitempty"`
	// CapacityMW is the project's capacity, for scale.
	CapacityMW float64 `json:"capacity_mw,omitempty"`
	// StudyPhase is the project's GIM study phase.
	StudyPhase string `json:"study_phase,omitempty"`
}

// changeField describes one diffable column: its machine name, its published
// label, how to render its value and how to classify a difference.
type changeField struct {
	name  string
	label string
	value func(ProjectRecord) string
	class ChangeClass
	// dateLike marks fields where empty -> value is a milestone being reached.
	dateLike bool
}

// diffFields is the ordered list of columns the differ compares.
//
// Order is fixed so that a re-run emits records in the same sequence and the
// batch objects are byte-identical.
//
// "Change indicators" is deliberately absent. It is ERCOT's own free-text
// summary of what it thinks changed, and in the live June-to-July 2026 pair it
// differed on 292 rows against 122 real COD moves — it churns by design and
// would swamp the signal. It is still captured on the snapshot record.
var diffFields = []changeField{
	{name: "study_phase", label: "GIM Study Phase", class: ClassStatusAdvance,
		value: func(r ProjectRecord) string { return r.StudyPhase }},
	{name: "projected_cod", label: "Projected COD", class: ClassCODSlip, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.ProjectedCOD) }},
	{name: "capacity_mw", label: "Capacity (MW)", class: ClassCapacityRevision,
		value: func(r ProjectRecord) string { return renderFloat(r.CapacityMW, r.CapacityStated) }},
	{name: "project_name", label: "Project Name", class: ClassFieldChange,
		value: func(r ProjectRecord) string { return r.ProjectName }},
	{name: "interconnecting_entity", label: "Interconnecting Entity", class: ClassFieldChange,
		value: func(r ProjectRecord) string { return r.InterconnectingEntity }},
	{name: "poi_location", label: "POI Location", class: ClassFieldChange,
		value: func(r ProjectRecord) string { return r.POI.Normalized }},
	{name: "county", label: "County", class: ClassFieldChange,
		value: func(r ProjectRecord) string { return r.County }},
	{name: "cdr_reporting_zone", label: "CDR Reporting Zone", class: ClassFieldChange,
		value: func(r ProjectRecord) string { return r.CDRReportingZone }},
	{name: "fuel", label: "Fuel", class: ClassFieldChange,
		value: func(r ProjectRecord) string { return r.Fuel }},
	{name: "technology", label: "Technology", class: ClassFieldChange,
		value: func(r ProjectRecord) string { return r.Technology }},
	{name: "generation_class", label: "Generation class (derived)", class: ClassFieldChange,
		value: func(r ProjectRecord) string { return string(r.Class) }},
	{name: "site_control_proof_approved", label: "Approval Date for Submission of Proof of Site Control", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.Milestones.SiteControlProofApproved) }},
	{name: "screening_study_started", label: "Screening Study Started", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.Milestones.ScreeningStudyStarted) }},
	{name: "screening_study_complete", label: "Screening Study Complete", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.Milestones.ScreeningStudyComplete) }},
	{name: "fis_requested", label: "FIS Requested", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.Milestones.FISRequested) }},
	{name: "fis_approved", label: "FIS Approved", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.Milestones.FISApproved) }},
	{name: "economic_study_required", label: "Economic Study Required", class: ClassFieldChange,
		value: func(r ProjectRecord) string { return r.EconomicStudyRequired }},
	{name: "ia_signed", label: "IA Signed", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.Milestones.IASigned) }},
	{name: "financial_security_and_ntp", label: "Financial Security and Notice to Proceed Provided", class: ClassFieldChange,
		value: func(r ProjectRecord) string { return r.FinancialSecurityAndNTP }},
	{name: "air_permit", label: "Air Permit", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderPermit(r.Permits.Air) }},
	{name: "ghg_permit", label: "GHG Permit", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderPermit(r.Permits.GHG) }},
	{name: "water_availability", label: "Water Availability", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderPermit(r.Permits.Water) }},
	{name: "planning_guide_6_9_1", label: "Meets Planning Guide Section 6.9(1) Requirements for Inclusion in Planning Models", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.PlanningGuide.Section69Part1) }},
	{name: "planning_guide_6_9_all", label: "Meets All Planning Guide Section 6.9 Requirements for Inclusion in Planning Models", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.PlanningGuide.Section69All) }},
	{name: "planning_guide_qsa_5_9", label: "Meets Planning Guide QSA (Section 5.9) Prerequisites", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.PlanningGuide.QSASection59) }},
	{name: "construction_start", label: "Construction Start", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.Milestones.ConstructionStart) }},
	{name: "construction_end", label: "Construction End", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.Milestones.ConstructionEnd) }},
	{name: "approved_for_energization", label: "Approved for Energization", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.Milestones.ApprovedForEnergization) }},
	{name: "approved_for_synchronization", label: "Approved for Synchronization", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.Milestones.ApprovedForSync) }},
	{name: "model_ready_date", label: "Model Ready Date", class: ClassMilestoneReached, dateLike: true,
		value: func(r ProjectRecord) string { return renderDate(r.Milestones.ModelReadyDate) }},
	{name: "comment", label: "Comment", class: ClassFieldChange,
		value: func(r ProjectRecord) string { return r.Comment }},
}

// renderDate formats a date for comparison and display. The zero time — which
// is what ERCOT's 1-1-1900 sentinel and a blank cell both become — renders
// empty, so a sentinel is never mistaken for a real 1900 date.
func renderDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02")
}

// renderFloat formats a megawatt value, distinguishing a blank cell from 0.
func renderFloat(v float64, stated bool) string {
	if !stated {
		return ""
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return ""
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// renderPermit formats a tri-state permit so that all three states are
// distinguishable in a diff: a date, "Not Required", or empty for
// required-but-not-obtained.
func renderPermit(p Permit) string {
	switch p.State {
	case PermitObtained:
		return renderDate(p.Date)
	case PermitNotRequired:
		return "Not Required"
	case PermitAbsent:
		return ""
	case PermitUnrecognised:
		return p.Raw
	default:
		return ""
	}
}

// EditionSnapshot is one parsed edition reduced to what the differ needs.
type EditionSnapshot struct {
	// Period is the edition's calendar month and the ordering key.
	Period Period
	// PublishDate is the edition's publication timestamp, used as ObservedAt.
	PublishDate time.Time
	// Projects maps INR to the project as published in this edition.
	Projects map[string]ProjectRecord
	// Dataset names which sheet these projects came from.
	Dataset string
}

// Diff compares two consecutive editions of one dataset and returns the change
// records between them, ordered deterministically.
//
// from must be the older edition. Records are ordered by INR and then by the
// fixed [diffFields] order, so a re-run of the same pair emits byte-identical
// output and the store upserts rather than duplicating.
func Diff(from, to EditionSnapshot) []ChangeRecord {
	dataset := to.Dataset
	if dataset == "" {
		dataset = from.Dataset
	}

	// A stable union of the INRs on both sides.
	seen := make(map[string]struct{}, len(from.Projects)+len(to.Projects))
	inrs := make([]string, 0, len(from.Projects)+len(to.Projects))
	for id := range from.Projects {
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			inrs = append(inrs, id)
		}
	}
	for id := range to.Projects {
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			inrs = append(inrs, id)
		}
	}
	slices.Sort(inrs)

	out := make([]ChangeRecord, 0, len(inrs)/4)
	for _, id := range inrs {
		before, hadBefore := from.Projects[id]
		after, hadAfter := to.Projects[id]

		base := ChangeRecord{
			RecordType:      RecordTypeChange,
			INR:             id,
			BaseINR:         baseINR(id),
			SplitSuffix:     splitSuffix(id),
			FromPeriod:      from.Period.String(),
			ToPeriod:        to.Period.String(),
			FromPublishDate: from.PublishDate,
			ToPublishDate:   to.PublishDate,
			Dataset:         dataset,
		}

		switch {
		case !hadBefore && hadAfter:
			rec := base
			rec.Field = existenceField
			rec.Label = "Project present in report"
			rec.Class = ClassAppeared
			rec.OldValue = ""
			rec.NewValue = "present"
			applyContext(&rec, after)
			out = append(out, rec)
			continue
		case hadBefore && !hadAfter:
			rec := base
			rec.Field = existenceField
			rec.Label = "Project present in report"
			rec.Class = ClassVanished
			rec.OldValue = "present"
			rec.NewValue = ""
			applyContext(&rec, before)
			out = append(out, rec)
			continue
		case !hadBefore && !hadAfter:
			continue
		}

		for _, f := range diffFields {
			oldVal, newVal := f.value(before), f.value(after)
			if oldVal == newVal {
				continue
			}
			rec := base
			rec.Field = f.name
			rec.Label = f.label
			rec.OldValue = oldVal
			rec.NewValue = newVal
			rec.Class = classify(f, oldVal, newVal)
			if f.name == "projected_cod" {
				rec.SlipDays = dayDelta(before.ProjectedCOD, after.ProjectedCOD)
			}
			applyContext(&rec, after)
			out = append(out, rec)
		}
	}
	return out
}

// classify resolves the change class for one field difference.
func classify(f changeField, oldVal, newVal string) ChangeClass {
	if f.name == "projected_cod" {
		switch {
		case oldVal == "" || newVal == "":
			// A COD appearing or disappearing is not slippage; calling it a
			// slip would corrupt any cumulative-days figure.
			return ClassMilestoneReached
		case newVal > oldVal: // ISO dates sort lexicographically
			return ClassCODSlip
		default:
			return ClassCODPullIn
		}
	}
	if f.dateLike && f.class == ClassMilestoneReached {
		if oldVal == "" && newVal != "" {
			return ClassMilestoneReached
		}
		// A milestone date being revised or cleared is not "reached".
		return ClassFieldChange
	}
	return f.class
}

// applyContext copies the project attributes carried on every change record.
func applyContext(rec *ChangeRecord, p ProjectRecord) {
	rec.ProjectName = p.ProjectName
	rec.County = p.County
	rec.GenClass = p.Class
	rec.CapacityMW = p.CapacityMW
	rec.StudyPhase = p.StudyPhase
}

// dayDelta returns the whole-day difference between two dates, positive when
// b is later. Either side being zero yields 0.
func dayDelta(a, b time.Time) int {
	if a.IsZero() || b.IsZero() {
		return 0
	}
	return int(math.Round(b.Sub(a).Hours() / 24))
}

// CODSlipSummary aggregates a project's commercial-operation-date movement
// across every edition pair it appears in.
//
// Repeated slippage is itself a signal: a project that has moved its COD four
// times for a cumulative 900 days is a materially different proposition from
// one that has moved once by 30, and the two are indistinguishable from the
// current COD alone.
type CODSlipSummary struct {
	// INR is the project the movement belongs to.
	INR string `json:"inr"`
	// SlipCount is how many times the COD moved later.
	SlipCount int `json:"slip_count"`
	// PullInCount is how many times it moved earlier.
	PullInCount int `json:"pull_in_count"`
	// CumulativeSlipDays is the signed total across every move: slips add,
	// pull-ins subtract.
	CumulativeSlipDays int `json:"cumulative_slip_days"`
	// TotalSlipDays counts only the later moves, ignoring pull-ins.
	TotalSlipDays int `json:"total_slip_days"`
	// FirstObserved and LastObserved are the periods of the first and last
	// movement.
	FirstObserved string `json:"first_observed,omitempty"`
	// LastObserved is the period of the last movement.
	LastObserved string `json:"last_observed,omitempty"`
	// OriginalCOD is the COD before the first observed move.
	OriginalCOD string `json:"original_cod,omitempty"`
	// LatestCOD is the COD after the last observed move.
	LatestCOD string `json:"latest_cod,omitempty"`
}

// SummarizeCODSlips aggregates COD movement per INR across any set of change
// records, in any order.
//
// This is the "make it derivable" half of the requirement: every input it needs
// (SlipDays, the two periods, the old and new values) is on the emitted
// records, so the same aggregation is expressible in SQL over the gis_change
// dataset —
//
//	SELECT inr, COUNT(*) AS slip_count, SUM(slip_days) AS cumulative_days
//	FROM gis_change WHERE class = 'cod_slip' GROUP BY inr
//
// — and this function exists so the CLI and tests do not have to reimplement it.
// The result is sorted by cumulative slip, descending.
func SummarizeCODSlips(changes []ChangeRecord) []CODSlipSummary {
	type acc struct {
		s        CODSlipSummary
		firstKey string
		lastKey  string
	}
	byINR := map[string]*acc{}
	for _, ch := range changes {
		if ch.Field != "projected_cod" {
			continue
		}
		if ch.Class != ClassCODSlip && ch.Class != ClassCODPullIn {
			continue
		}
		a, ok := byINR[ch.INR]
		if !ok {
			a = &acc{s: CODSlipSummary{INR: ch.INR}}
			byINR[ch.INR] = a
		}
		if ch.Class == ClassCODSlip {
			a.s.SlipCount++
			a.s.TotalSlipDays += ch.SlipDays
		} else {
			a.s.PullInCount++
		}
		a.s.CumulativeSlipDays += ch.SlipDays

		key := ch.ToPeriod
		if a.firstKey == "" || key < a.firstKey {
			a.firstKey = key
			a.s.FirstObserved = ch.ToPeriod
			a.s.OriginalCOD = ch.OldValue
		}
		if key > a.lastKey {
			a.lastKey = key
			a.s.LastObserved = ch.ToPeriod
			a.s.LatestCOD = ch.NewValue
		}
	}
	out := make([]CODSlipSummary, 0, len(byINR))
	for _, a := range byINR {
		out = append(out, a.s)
	}
	slices.SortFunc(out, func(x, y CODSlipSummary) int {
		if c := cmp.Compare(y.CumulativeSlipDays, x.CumulativeSlipDays); c != 0 {
			return c
		}
		return strings.Compare(x.INR, y.INR)
	})
	return out
}

// changeNaturalKey is the deterministic key of a change record.
func changeNaturalKey(rec ChangeRecord) []string {
	return []string{rec.Dataset, rec.INR, rec.Field, rec.FromPeriod, rec.ToPeriod}
}

// String renders a change for logs and the run manifest.
func (r ChangeRecord) String() string {
	return fmt.Sprintf("%s %s %s: %q -> %q (%s->%s)",
		r.INR, r.Field, r.Class, r.OldValue, r.NewValue, r.FromPeriod, r.ToPeriod)
}
