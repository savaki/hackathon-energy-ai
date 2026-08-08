package eia_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/eia"
)

func TestParseStatus_extractsCodeFromFullTextPrefix(t *testing.T) {
	t.Parallel()
	// Every cell value below is copied verbatim from the June 2026 release.
	cases := []struct {
		name     string
		cell     string
		wantCode eia.StatusCode
		wantText string
	}{
		{
			name:     "planned",
			cell:     "(P) Planned for installation, but regulatory approvals not initiated",
			wantCode: eia.StatusPlanned,
			wantText: "Planned for installation, but regulatory approvals not initiated",
		},
		{
			name:     "regulatory pending",
			cell:     "(L) Regulatory approvals pending. Not under construction",
			wantCode: eia.StatusRegulatoryPending,
			wantText: "Regulatory approvals pending. Not under construction",
		},
		{
			name:     "regulatory approved",
			cell:     "(T) Regulatory approvals received. Not under construction",
			wantCode: eia.StatusRegulatoryApproved,
			wantText: "Regulatory approvals received. Not under construction",
		},
		{
			name:     "under construction at most half",
			cell:     "(U) Under construction, less than or equal to 50 percent complete",
			wantCode: eia.StatusUnderConstructionLE50,
			wantText: "Under construction, less than or equal to 50 percent complete",
		},
		{
			name:     "under construction over half",
			cell:     "(V) Under construction, more than 50 percent complete",
			wantCode: eia.StatusUnderConstructionGT50,
			wantText: "Under construction, more than 50 percent complete",
		},
		{
			name:     "two letter code is not truncated to one",
			cell:     "(TS) Construction complete, but not yet in commercial operation",
			wantCode: eia.StatusConstructionComplete,
			wantText: "Construction complete, but not yet in commercial operation",
		},
		{
			name:     "operating",
			cell:     "(OP) Operating",
			wantCode: eia.StatusOperating,
			wantText: "Operating",
		},
		{
			name:     "standby from the operating sheet",
			cell:     "(SB) Standby/Backup: available for service but not normally used",
			wantCode: eia.StatusStandby,
			wantText: "Standby/Backup: available for service but not normally used",
		},
		{
			name:     "leading and trailing whitespace is tolerated",
			cell:     "  (V) Under construction, more than 50 percent complete  ",
			wantCode: eia.StatusUnderConstructionGT50,
			wantText: "Under construction, more than 50 percent complete",
		},
		{
			name:     "non-breaking space around the code",
			cell:     "(TS) Construction complete, but not yet in commercial operation",
			wantCode: eia.StatusConstructionComplete,
			wantText: "Construction complete, but not yet in commercial operation",
		},
		{
			name:     "lower case code is normalised",
			cell:     "(op) Operating",
			wantCode: eia.StatusOperating,
			wantText: "Operating",
		},
		{
			name:     "code with no description",
			cell:     "(P)",
			wantCode: eia.StatusPlanned,
			wantText: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, text, err := eia.ParseStatus(tc.cell)
			if err != nil {
				t.Fatalf("ParseStatus(%q) error = %v, want nil", tc.cell, err)
			}
			if code != tc.wantCode {
				t.Errorf("code = %q, want %q", code, tc.wantCode)
			}
			if text != tc.wantText {
				t.Errorf("text = %q, want %q", text, tc.wantText)
			}
		})
	}
}

func TestParseStatus_blankCellIsNotAnError(t *testing.T) {
	t.Parallel()
	// EIA writes a single space, not an empty string, for "not applicable".
	for _, cell := range []string{"", " ", "   ", " ", "\t\n"} {
		code, text, err := eia.ParseStatus(cell)
		if err != nil {
			t.Errorf("ParseStatus(%q) error = %v, want nil", cell, err)
		}
		if code != "" || text != "" {
			t.Errorf("ParseStatus(%q) = (%q, %q), want empty", cell, code, text)
		}
	}
}

func TestParseStatus_missingPrefixReportsErrNoStatusCode(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, cell string }{
		{"bare description", "Under construction, more than 50 percent complete"},
		{"unterminated prefix", "(V Under construction"},
		{"empty prefix", "() Under construction"},
		{"prefix not at the start", "Status (V) more than 50 percent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, text, err := eia.ParseStatus(tc.cell)
			if !errors.Is(err, eia.ErrNoStatusCode) {
				t.Fatalf("error = %v, want one wrapping ErrNoStatusCode", err)
			}
			if code != "" {
				t.Errorf("code = %q, want empty on failure", code)
			}
			// The original text must survive so the row stays usable.
			if text == "" {
				t.Error("text = empty, want the original cell preserved")
			}
			if !strings.Contains(err.Error(), strings.TrimSpace(tc.cell)) {
				t.Errorf("error %q does not quote the offending cell", err)
			}
		})
	}
}

func TestStatusCode_ladderIsStrictlyOrdered(t *testing.T) {
	t.Parallel()
	ladder := eia.LadderCodes()
	if len(ladder) != eia.LadderLength {
		t.Fatalf("LadderCodes() has %d entries, LadderLength = %d", len(ladder), eia.LadderLength)
	}
	want := []eia.StatusCode{
		eia.StatusPlanned,
		eia.StatusRegulatoryPending,
		eia.StatusRegulatoryApproved,
		eia.StatusUnderConstructionLE50,
		eia.StatusUnderConstructionGT50,
		eia.StatusConstructionComplete,
		eia.StatusOperating,
	}
	for i, code := range ladder {
		if code != want[i] {
			t.Errorf("ladder[%d] = %q, want %q", i, code, want[i])
		}
		if got := code.Rank(); got != i+1 {
			t.Errorf("%q.Rank() = %d, want %d", code, got, i+1)
		}
		if !code.OnLadder() {
			t.Errorf("%q.OnLadder() = false, want true", code)
		}
	}
	// The point of the ladder: a plain string comparison gets this wrong.
	if !(eia.StatusUnderConstructionLE50.Rank() < eia.StatusConstructionComplete.Rank()) {
		t.Error("rank ordering broken: (U) must precede (TS)")
	}
	if !("TS" < "U") {
		t.Fatal("precondition changed: the test below assumes string order disagrees with rank order")
	}
}

func TestStatusCode_offLadderCodesHaveNoRank(t *testing.T) {
	t.Parallel()
	for _, code := range []eia.StatusCode{
		eia.StatusStandby, eia.StatusOutOfServiceShort,
		eia.StatusOutOfServiceLong, eia.StatusRetired,
	} {
		if got := code.Rank(); got != 0 {
			t.Errorf("%q.Rank() = %d, want 0 for an availability code", code, got)
		}
		if code.OnLadder() {
			t.Errorf("%q.OnLadder() = true, want false", code)
		}
		if !code.Known() {
			t.Errorf("%q.Known() = false, want true", code)
		}
	}
}

func TestStatusCode_unknownCodeIsPreservedNotCollapsed(t *testing.T) {
	t.Parallel()
	code, text, err := eia.ParseStatus("(ZZ) Some future EIA status")
	if err != nil {
		t.Fatalf("ParseStatus error = %v, want nil", err)
	}
	if code != eia.StatusCode("ZZ") {
		t.Errorf("code = %q, want ZZ preserved verbatim", code)
	}
	if code.Known() {
		t.Error("Known() = true for an unrecognised code")
	}
	if code.Rank() != 0 || code.OnLadder() {
		t.Error("an unrecognised code must not be placed on the ladder")
	}
	if text != "Some future EIA status" {
		t.Errorf("text = %q", text)
	}
}

func TestStatusCode_advancedOnlyComparesLadderCodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		from eia.StatusCode
		to   eia.StatusCode
		want bool
	}{
		{"forward one rung", eia.StatusPlanned, eia.StatusRegulatoryPending, true},
		{"forward several rungs", eia.StatusPlanned, eia.StatusOperating, true},
		{"same rung", eia.StatusUnderConstructionLE50, eia.StatusUnderConstructionLE50, false},
		{"backwards", eia.StatusOperating, eia.StatusPlanned, false},
		{"U to V is progress", eia.StatusUnderConstructionLE50, eia.StatusUnderConstructionGT50, true},
		{"operating to standby is not a regression", eia.StatusOperating, eia.StatusStandby, false},
		{"standby to operating is not progress", eia.StatusStandby, eia.StatusOperating, false},
		{"unknown source", "", eia.StatusOperating, false},
		{"unknown target", eia.StatusPlanned, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.from.Advanced(tc.to); got != tc.want {
				t.Errorf("%q.Advanced(%q) = %v, want %v", tc.from, tc.to, got, tc.want)
			}
		})
	}
}

func TestStatusCode_stringAndDescription(t *testing.T) {
	t.Parallel()
	if got := eia.StatusConstructionComplete.String(); got != "(TS)" {
		t.Errorf("String() = %q, want (TS)", got)
	}
	if got := eia.StatusCode("").String(); got != "()" {
		t.Errorf("empty String() = %q, want ()", got)
	}
	if got := eia.StatusPlanned.Description(); !strings.HasPrefix(got, "Planned for installation") {
		t.Errorf("Description() = %q", got)
	}
	if got := eia.StatusCode("ZZ").Description(); got != "" {
		t.Errorf("unknown Description() = %q, want empty", got)
	}
	// A code that round-tripped through JSON in lower case still resolves.
	if eia.StatusCode(" ts ").Rank() != eia.StatusConstructionComplete.Rank() {
		t.Error("Rank() should normalise case and whitespace")
	}
}
