package eia

import (
	"errors"
	"fmt"
	"strings"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// ErrNoStatusCode is wrapped by the error [ParseStatus] returns when a status
// cell carries no parenthesised code prefix. It is deliberately an error and
// not a silent [StatusUnknown]: EIA has published the code in that position on
// every release inspected, so its absence means the format changed and a
// consumer relying on [StatusCode.Rank] would otherwise see every project
// silently flatten to rank zero.
var ErrNoStatusCode = errors.New("eia: status cell has no (CODE) prefix")

// StatusCode is the short code EIA embeds in the parenthesised prefix of the
// Status cell, for example "P" in
// "(P) Planned for installation, but regulatory approvals not initiated".
//
// Codes are compared as uppercase strings. An unrecognised code is preserved
// verbatim rather than mapped to a catch-all, so a new EIA code appears in the
// data as itself instead of vanishing.
type StatusCode string

// Construction-progress ladder, in order. These are the codes that appear on
// the Planned sheet and they describe how far a project has physically and
// procedurally advanced.
const (
	// StatusPlanned is "(P) Planned for installation, but regulatory approvals
	// not initiated" — the earliest state EIA records.
	StatusPlanned StatusCode = "P"
	// StatusRegulatoryPending is "(L) Regulatory approvals pending. Not under
	// construction".
	StatusRegulatoryPending StatusCode = "L"
	// StatusRegulatoryApproved is "(T) Regulatory approvals received. Not under
	// construction".
	StatusRegulatoryApproved StatusCode = "T"
	// StatusUnderConstructionLE50 is "(U) Under construction, less than or
	// equal to 50 percent complete".
	StatusUnderConstructionLE50 StatusCode = "U"
	// StatusUnderConstructionGT50 is "(V) Under construction, more than 50
	// percent complete". The U/V split is the percent-complete signal ERCOT
	// does not have.
	StatusUnderConstructionGT50 StatusCode = "V"
	// StatusConstructionComplete is "(TS) Construction complete, but not yet in
	// commercial operation".
	StatusConstructionComplete StatusCode = "TS"
	// StatusOperating is "(OP) Operating". It appears on the Planned sheet too,
	// for units that reached commercial operation between EIA's data cut and
	// publication.
	StatusOperating StatusCode = "OP"
)

// Off-ladder codes. These describe an operating unit's availability rather than
// a project's progress toward existing, so they carry no ladder rank: a standby
// unit is not "less built" than an operating one. They appear on the Operating
// and Retired sheets.
const (
	// StatusStandby is "(SB) Standby/Backup: available for service but not
	// normally used".
	StatusStandby StatusCode = "SB"
	// StatusOutOfServiceShort is "(OA) Out of service — was not used for some
	// or all of the reporting period and is NOT expected to be returned to
	// service in the next calendar year".
	StatusOutOfServiceShort StatusCode = "OA"
	// StatusOutOfServiceLong is "(OS) Out of service — was not used for some or
	// all of the reporting period but is expected to be returned to service in
	// the next calendar year".
	StatusOutOfServiceLong StatusCode = "OS"
	// StatusRetired is "(RE) Retired — no longer in service and not expected to
	// be returned to service".
	StatusRetired StatusCode = "RE"
)

// LadderLength is the number of rungs on the construction-progress ladder.
// [StatusCode.Rank] returns 1..LadderLength for a ladder code.
const LadderLength = 7

// ladder maps each on-ladder code to its 1-based rank.
var ladder = map[StatusCode]int{
	StatusPlanned:               1,
	StatusRegulatoryPending:     2,
	StatusRegulatoryApproved:    3,
	StatusUnderConstructionLE50: 4,
	StatusUnderConstructionGT50: 5,
	StatusConstructionComplete:  6,
	StatusOperating:             7,
}

// knownDescriptions is used only by [StatusCode.Description] as a fallback when
// a caller has a bare code and no cell text. The authoritative description for
// an emitted record is the text EIA actually published, which [ParseStatus]
// returns alongside the code.
var knownDescriptions = map[StatusCode]string{
	StatusPlanned:               "Planned for installation, but regulatory approvals not initiated",
	StatusRegulatoryPending:     "Regulatory approvals pending. Not under construction",
	StatusRegulatoryApproved:    "Regulatory approvals received. Not under construction",
	StatusUnderConstructionLE50: "Under construction, less than or equal to 50 percent complete",
	StatusUnderConstructionGT50: "Under construction, more than 50 percent complete",
	StatusConstructionComplete:  "Construction complete, but not yet in commercial operation",
	StatusOperating:             "Operating",
	StatusStandby:               "Standby/Backup: available for service but not normally used",
	StatusOutOfServiceShort:     "Out of service and not expected to return in the next calendar year",
	StatusOutOfServiceLong:      "Out of service but expected to return in the next calendar year",
	StatusRetired:               "Retired and not expected to return to service",
}

// LadderCodes returns the construction-progress ladder in ascending order.
// The returned slice is a fresh copy and is safe to modify.
func LadderCodes() []StatusCode {
	return []StatusCode{
		StatusPlanned,
		StatusRegulatoryPending,
		StatusRegulatoryApproved,
		StatusUnderConstructionLE50,
		StatusUnderConstructionGT50,
		StatusConstructionComplete,
		StatusOperating,
	}
}

// Rank returns the code's 1-based position on the construction-progress ladder,
// or 0 for a code that is not on it (an availability code, or one EIA added
// after this was written).
//
// Rank is the field stage inference should compare. Comparing the codes
// themselves is a string comparison that silently orders "TS" before "U".
func (c StatusCode) Rank() int { return ladder[c.normalise()] }

// OnLadder reports whether the code describes construction progress, and
// therefore whether [StatusCode.Rank] is meaningful for it.
func (c StatusCode) OnLadder() bool { return c.Rank() > 0 }

// Known reports whether the code is one this package recognises. An unknown
// code is still carried through to the emitted record; Known is how a consumer
// tells "EIA published something new" from "this project has no status".
func (c StatusCode) Known() bool {
	_, ok := knownDescriptions[c.normalise()]
	return ok
}

// Description returns the canonical EIA wording for the code, or "" if the code
// is unrecognised. Prefer the text [ParseStatus] returns from the file itself;
// this exists for a code obtained from a checkpoint or a config value.
func (c StatusCode) Description() string { return knownDescriptions[c.normalise()] }

// String returns the code as EIA writes it, parenthesised.
func (c StatusCode) String() string {
	if c == "" {
		return "()"
	}
	return "(" + string(c.normalise()) + ")"
}

// normalise upper-cases and trims a code so that a value that round-tripped
// through JSON or a spreadsheet cell still matches.
func (c StatusCode) normalise() StatusCode {
	return StatusCode(strings.ToUpper(strings.TrimSpace(string(c))))
}

// Advanced reports whether other is further along the ladder than c.
//
// It is false whenever either code is off-ladder, which is the conservative
// answer: a unit moving from (OP) to (SB) has not regressed in construction
// terms, it has changed availability, and reporting that as a stage change
// would generate a false signal.
func (c StatusCode) Advanced(other StatusCode) bool {
	a, b := c.Rank(), other.Rank()
	return a > 0 && b > 0 && b > a
}

// ParseStatus splits an EIA-860M status cell into its code and its description.
//
// The cell arrives as the full sentence with the code in a parenthesised
// prefix, so "(TS) Construction complete, but not yet in commercial operation"
// yields StatusConstructionComplete and the text after the prefix. Surrounding
// whitespace, non-breaking spaces and the single-space cells EIA writes for
// "not applicable" are normalised first.
//
// A blank cell returns ("", "", nil): a missing status is real data, not a
// parse failure. A non-blank cell with no parenthesised prefix returns an error
// wrapping [ErrNoStatusCode] along with the original text, so the caller can
// log the cell and keep the row.
func ParseStatus(cell string) (StatusCode, string, error) {
	s := field.Norm(cell)
	if s == "" {
		return "", "", nil
	}
	if !strings.HasPrefix(s, "(") {
		return "", s, fmt.Errorf("%w: %q", ErrNoStatusCode, s)
	}
	end := strings.IndexByte(s, ')')
	if end < 0 {
		return "", s, fmt.Errorf("%w: unterminated prefix in %q", ErrNoStatusCode, s)
	}
	code := StatusCode(s[1:end]).normalise()
	if code == "" {
		return "", s, fmt.Errorf("%w: empty prefix in %q", ErrNoStatusCode, s)
	}
	return code, strings.TrimSpace(s[end+1:]), nil
}
