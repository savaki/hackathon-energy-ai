package ercot

import (
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// TestClassify_BatteryHidesUnderFuelOTH is the classification rule that matters
// most: 881 of the 1,797 live Large Gen rows carry Fuel="OTH" and 877 of those
// are batteries. Reading Fuel alone reports half the queue as "other".
func TestClassify_BatteryHidesUnderFuelOTH(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		fuel, tech string
		want       GenerationClass
	}{
		{"oth_ba_is_a_battery", "OTH", "BA", ClassBattery},
		{"blank_fuel_ba_is_a_battery", "", "BA", ClassBattery},
		{"sol_ba_is_still_a_battery", "SOL", "BA", ClassBattery},
		{"lowercase_oth_ba", "oth", "ba", ClassBattery},
		{"padded_oth_ba", " OTH ", " BA ", ClassBattery},
		{"oth_without_ba_is_other", "OTH", "OT", ClassOther},
		{"solar", "SOL", "PV", ClassSolar},
		{"wind", "WIN", "WT", ClassWind},
		{"gas_combined_cycle", "GAS", "CC", ClassGasCombinedCycle},
		{"gas_turbine", "GAS", "GT", ClassGasTurbine},
		{"gas_reciprocating_engine", "GAS", "IC", ClassGasEngine},
		{"gas_steam_turbine", "GAS", "ST", ClassSteamTurbine},
		{"gas_unknown_prime_mover_is_still_gas", "GAS", "ZZ", ClassGasTurbine},
		{"nuclear", "NUC", "ST", ClassNuclear},
		{"hydro", "HYD", "HY", ClassHydro},
		{"water_is_hydro", "WAT", "", ClassHydro},
		{"oil", "OIL", "IC", ClassOil},
		{"both_blank_is_unknown", "", "", ClassUnknown},
		{"technology_only_pv", "", "PV", ClassSolar},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Classify(tc.fuel, tc.tech); got != tc.want {
				t.Errorf("Classify(%q, %q) = %q, want %q", tc.fuel, tc.tech, got, tc.want)
			}
		})
	}
}

func TestGenerationClass_Predicates(t *testing.T) {
	t.Parallel()
	if !ClassBattery.IsStorage() {
		t.Error("battery should be storage")
	}
	if ClassBattery.IsRenewable() {
		t.Error("a battery is not generation and must not be reported as renewable")
	}
	for _, g := range []GenerationClass{ClassGasCombinedCycle, ClassGasTurbine, ClassGasEngine} {
		if !g.IsGas() {
			t.Errorf("%q should be gas", g)
		}
	}
	if ClassSteamTurbine.IsGas() {
		t.Error("a bare steam turbine is not necessarily gas")
	}
}

// TestClassifyFuelText covers the update sheets, which spell the fuel out and
// carry no Technology column at all.
func TestClassifyFuelText(t *testing.T) {
	t.Parallel()
	tests := map[string]GenerationClass{
		"Battery Storage": ClassBattery,
		"battery storage": ClassBattery,
		"Solar":           ClassSolar,
		"Wind":            ClassWind,
		"Nuclear":         ClassNuclear,
		"":                ClassUnknown,
		"SOL":             ClassSolar, // a coded value still resolves
	}
	for in, want := range tests {
		if got := ClassifyFuelText(in); got != want {
			t.Errorf("ClassifyFuelText(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestParsePermit_TriState is the distinction docs/SOURCES.md insists on: blank
// means required-but-not-obtained, "Not Required" means it does not apply, a
// date means it is in hand. Collapsing them to a bool destroys stage signal.
func TestParsePermit_TriState(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		raw       string
		present   bool
		wantState PermitState
		wantDate  bool
	}{
		{"blank_means_required_not_obtained", "", true, PermitRequiredNotObtained, false},
		{"whitespace_only_is_blank", "   ", true, PermitRequiredNotObtained, false},
		{"literal_not_required", "Not Required", true, PermitNotRequired, false},
		{"not_required_case_insensitive", "NOT REQUIRED", true, PermitNotRequired, false},
		{"a_date_means_obtained", "05/30/2018", true, PermitObtained, true},
		{"iso_date_means_obtained", "2018-05-30", true, PermitObtained, true},
		{"absent_column_is_not_blank", "", false, PermitAbsent, false},
		{"null_sentinel_is_not_obtained", "1-1-1900", true, PermitRequiredNotObtained, false},
		{"unrecognised_value_is_preserved", "Pending review", true, PermitUnrecognised, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ParsePermit(tc.raw, tc.present)
			if got.State != tc.wantState {
				t.Errorf("State = %q, want %q", got.State, tc.wantState)
			}
			if got.Date.IsZero() == tc.wantDate {
				t.Errorf("Date = %v, wantNonZero=%v", got.Date, tc.wantDate)
			}
			if tc.present && strings.TrimSpace(tc.raw) != "" && got.Raw == "" {
				t.Error("Raw must be preserved for a cell with content")
			}
		})
	}
}

func TestPermit_Predicates(t *testing.T) {
	t.Parallel()
	if !ParsePermit("05/30/2018", true).Obtained() {
		t.Error("a dated permit should be Obtained")
	}
	if !ParsePermit("", true).Outstanding() {
		t.Error("a blank permit should be Outstanding — that is the stage signal")
	}
	if ParsePermit("Not Required", true).Outstanding() {
		t.Error(`"Not Required" is not outstanding`)
	}
	if ParsePermit("", false).Outstanding() {
		t.Error("an absent column must not read as outstanding")
	}
}

// TestNullDateSentinel_1_1_1900 asserts the sentinel never becomes a year-1900
// date. ERCOT's own note: a "1-1-1900" date signifies that an actual date is
// not available, typically for data migrated from the legacy GINR database.
func TestNullDateSentinel_1_1_1900(t *testing.T) {
	t.Parallel()
	// Every spelling observed or plausible. field.Date owns this behaviour;
	// this test pins it because the whole date model depends on it.
	for _, s := range []string{
		"1-1-1900", "1/1/1900", "01-01-1900", "01/01/1900",
		"1900-01-01", "1-1-1900 0:00", "1",
	} {
		got, err := field.Date(s)
		if err != nil {
			t.Errorf("field.Date(%q) errored: %v", s, err)
			continue
		}
		if !got.IsZero() {
			t.Errorf("field.Date(%q) = %v, want the zero time (never year 1900)", s, got)
		}
		if got.Year() == 1900 {
			t.Errorf("field.Date(%q) produced a year-1900 date, which poisons every date calculation", s)
		}
	}

	// And a real date still parses.
	real, err := field.Date("12/03/2026")
	if err != nil || real.IsZero() {
		t.Fatalf("field.Date(\"12/03/2026\") = %v, %v; want a real date", real, err)
	}
	if real.Year() != 2026 || real.Month() != time.December || real.Day() != 3 {
		t.Errorf("field.Date(\"12/03/2026\") = %v, want 2026-12-03", real)
	}
}

// TestParseCapacity_ZeroAndNegativeAreRealData: ERCOT reports repowering as a
// net change, so zero and negative megawatts are valid values that must never
// be rejected or coerced.
func TestParseCapacity_ZeroAndNegativeAreRealData(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in         string
		wantVal    float64
		wantStated bool
	}{
		{"162.1", 162.1, true},
		{"0", 0, true},
		{"0.0", 0, true},
		{"-50", -50, true},
		{"-137.5", -137.5, true},
		{"1,380", 1380, true}, // thousands separator
		{"(25)", -25, true},   // accounting negative
		{"", 0, false},        // blank is not a zero
		{"   ", 0, false},     // whitespace is blank
	}
	for _, tc := range tests {
		got, stated := parseCapacity(tc.in)
		if got != tc.wantVal || stated != tc.wantStated {
			t.Errorf("parseCapacity(%q) = (%v, %v), want (%v, %v)", tc.in, got, stated, tc.wantVal, tc.wantStated)
		}
	}
}

// TestNormalizeINR_RejectsFootnoteRows: ERCOT prints footnote paragraphs
// directly beneath several tables, in the INR column. Without a shape check
// they become records with a 400-character primary key.
func TestNormalizeINR_RejectsFootnoteRows(t *testing.T) {
	t.Parallel()
	valid := []struct{ in, want string }{
		{"15INR0064b", "15INR0064B"},
		{"16INR0049", "16INR0049"},
		{"08INR0019b", "08INR0019B"},
		{"  24INR0233  ", "24INR0233"},
		{"13inr0010a", "13INR0010A"},
	}
	for _, tc := range valid {
		got, ok := NormalizeINR(tc.in)
		if !ok {
			t.Errorf("NormalizeINR(%q) rejected a valid INR", tc.in)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizeINR(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"* Includes only those projects cancelled after the developer makes a Full Interconnection Study (FIS) request.",
		"** The megawatt capacities for projects identified as repowering are reported on a net change basis",
		"INR",
		"Total",
		"Project Name",
		"1INR001",       // year too short
		"15INR",         // no sequence
		"15INR00641234", // sequence too long
		"15XYZ0064",
	}
	for _, in := range invalid {
		if got, ok := NormalizeINR(in); ok {
			t.Errorf("NormalizeINR(%q) accepted a non-INR as %q", in, got)
		}
	}
}

// TestINRSplitSuffix covers the project-split marker, which is the only in-band
// evidence that a blank milestone history is inherited rather than new.
func TestINRSplitSuffix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		inr        string
		wantSuffix string
		wantBase   string
	}{
		{"15INR0064B", "b", "15INR0064"},
		{"13INR0010A", "a", "13INR0010"},
		{"16INR0049", "", "16INR0049"},
	}
	for _, tc := range tests {
		if got := splitSuffix(tc.inr); got != tc.wantSuffix {
			t.Errorf("splitSuffix(%q) = %q, want %q", tc.inr, got, tc.wantSuffix)
		}
		if got := baseINR(tc.inr); got != tc.wantBase {
			t.Errorf("baseINR(%q) = %q, want %q", tc.inr, got, tc.wantBase)
		}
	}
}
