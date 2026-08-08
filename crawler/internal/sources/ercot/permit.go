package ercot

import (
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// PermitState is the tri-state of an ERCOT permit column.
//
// Air Permit, GHG Permit and Water Availability are NOT booleans. The workbook
// says so on its own notes row: "Blank cells on Air Permit, GHG Permit and
// Water Availability indicate the emission permits/proof of water supplies are
// required but have not been obtained or reported to ERCOT yet." A distinct
// literal "Not Required" means the permit does not apply to this project at
// all.
//
// Collapsing the two to a bool destroys real stage signal: a blank Air Permit
// on a gas project is an outstanding prerequisite and a leading indicator, and
// "Not Required" on a solar project is nothing at all. In the July 2026 Large
// Gen sheet the split is 1,260 blank, 514 "Not Required", 23 dated.
type PermitState string

const (
	// PermitAbsent means the column does not exist on this sheet. Distinct from
	// blank, which is a positive statement about the project.
	PermitAbsent PermitState = "absent"
	// PermitRequiredNotObtained is a blank cell: required, not yet obtained or
	// not yet reported to ERCOT.
	PermitRequiredNotObtained PermitState = "required_not_obtained"
	// PermitNotRequired is the literal "Not Required".
	PermitNotRequired PermitState = "not_required"
	// PermitObtained is a date: the permit is in hand.
	PermitObtained PermitState = "obtained"
	// PermitUnrecognised is a value that is neither blank, "Not Required" nor a
	// date. Preserved rather than discarded so a new ERCOT vocabulary term
	// surfaces as data instead of silently becoming "not obtained".
	PermitUnrecognised PermitState = "unrecognised"
)

// Permit is one tri-state permit column.
type Permit struct {
	// State is the tri-state (four, counting an absent column and an
	// unrecognised value).
	State PermitState `json:"state"`
	// Date is the issue date when State is PermitObtained, and the zero time
	// otherwise. The 1-1-1900 null sentinel yields a zero time with
	// State PermitObtained only if the cell really did carry a date; a
	// sentinel-only cell is treated as not obtained.
	Date time.Time `json:"date,omitempty"`
	// Raw is the cell exactly as published, always retained.
	Raw string `json:"raw,omitempty"`
}

// Obtained reports whether the permit is in hand.
func (p Permit) Obtained() bool { return p.State == PermitObtained }

// Outstanding reports whether the permit is required but not yet obtained —
// the state that carries the stage signal.
func (p Permit) Outstanding() bool { return p.State == PermitRequiredNotObtained }

// notRequiredTokens are the spellings of the "not required" value observed or
// plausibly emitted. Matching is on the normalised, lower-cased text.
var notRequiredTokens = map[string]struct{}{
	"not required": {},
	"not req":      {},
	"not req.":     {},
	"n/r":          {},
	"na":           {},
	"n/a":          {},
	"none":         {},
}

// ParsePermit interprets a permit cell.
//
// present reports whether the column exists at all: a 2018 workbook has the
// permit columns, but the update sheets do not, and "absent column" must not be
// reported as "required but not obtained".
func ParsePermit(raw string, present bool) Permit {
	if !present {
		return Permit{State: PermitAbsent}
	}
	norm := field.Norm(raw)
	p := Permit{Raw: norm}
	if norm == "" {
		p.State = PermitRequiredNotObtained
		return p
	}
	if _, ok := notRequiredTokens[strings.ToLower(norm)]; ok {
		p.State = PermitNotRequired
		return p
	}
	// field.Date collapses the 1-1-1900 legacy sentinel (and its many
	// spellings) to the zero time with a nil error, so a sentinel cell must not
	// be reported as obtained.
	if t, err := field.Date(norm); err == nil {
		if t.IsZero() {
			p.State = PermitRequiredNotObtained
			return p
		}
		p.State = PermitObtained
		p.Date = t
		return p
	}
	p.State = PermitUnrecognised
	return p
}
