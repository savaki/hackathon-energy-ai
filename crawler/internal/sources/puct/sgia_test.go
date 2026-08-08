package puct_test

import (
	"testing"

	"github.com/matt/energy-crawler/internal/sources/puct"
)

// Every description in this file is a verbatim string from PUCT docket 35077 or
// the daily filings feed, captured 2026-08-06. They are the reason the parser
// is shaped the way it is; do not "simplify" them.
func TestParseSGIA_liveDescriptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		description string
		filingParty string

		wantOK        bool
		wantTDU       string
		wantGenerator string
		wantProject   string
		wantKind      string
		wantConf      string
		wantAmendment bool
		wantAmendNum  int
		wantAmbiguous bool
		wantSwapped   bool
	}{
		{
			name:          "plain between and",
			description:   "ERCOT Standard Generation Interconnection Agreement between AEP Texas Inc. and BT Cantwell Solar, LLC",
			filingParty:   "AEP TEXAS INC.",
			wantOK:        true,
			wantTDU:       "AEP Texas Inc.",
			wantGenerator: "BT Cantwell Solar, LLC",
			wantKind:      puct.KindSGIA,
			wantConf:      puct.ConfidenceHigh,
		},
		{
			name:          "trailing parenthetical is the project not the company",
			description:   "Interconnection agreement between Oncor Electric Delivery Company LLC and Nextera Energy Resources Interconnection Holdings, LLC (Trojan Solar)",
			filingParty:   "ONCOR ELECTRIC DELIVERY COMPANY LLC",
			wantOK:        true,
			wantTDU:       "Oncor Electric Delivery Company LLC",
			wantGenerator: "Nextera Energy Resources Interconnection Holdings, LLC",
			wantProject:   "Trojan Solar",
			wantKind:      puct.KindInterconnectionAgreement,
			wantConf:      puct.ConfidenceHigh,
		},
		{
			name:          "uppercase with comma bearing generator and project",
			description:   "ERCOT STANDARD GENERATION INTERCONNECTION AGREEMENT BETWEEN ELECTRIC TRANSMISSION TEXAS, LLC AND BRP SEINE BESS LLC (BRP Seine BESS Project)",
			filingParty:   "ELECTRIC TRANSMISSION TEXAS, LLC",
			wantOK:        true,
			wantTDU:       "ELECTRIC TRANSMISSION TEXAS, LLC",
			wantGenerator: "BRP SEINE BESS LLC",
			wantProject:   "BRP Seine BESS Project",
			wantKind:      puct.KindSGIA,
			wantConf:      puct.ConfidenceHigh,
		},
		{
			name:          "comma before and",
			description:   "ERCOT STANDARD GENERATION INTERCONNECTION AGREEMENT BETWEEN CENTERPOINT ENERGY HOUSTON ELECTRIC, LLC AND COTTONWOOD BAYOU, LLC",
			filingParty:   "CENTERPOINT ENERGY HOUSTON ELECTRIC, LLC",
			wantOK:        true,
			wantTDU:       "CENTERPOINT ENERGY HOUSTON ELECTRIC, LLC",
			wantGenerator: "COTTONWOOD BAYOU, LLC",
			wantKind:      puct.KindSGIA,
			wantConf:      puct.ConfidenceHigh,
		},
		{
			name: "and inside the utility name splits at the last candidate",
			// "ACTING BY AND THROUGH" puts an "AND" inside party A. Splitting
			// on the first one yields "CITY OF SAN ANTONIO ACTING BY".
			description:   "FIFTH AMENDMENTTO INTERCONNECTION AGREEMENT BETWEEN CITY OF SAN ANTONIO ACTING BY AND THROUGH CITY PUBLIC SERVICE BOARD (CPS ENERGY) AND LCRA TRANSMISSIN SERVICES CORPORATION",
			filingParty:   "LCRA TRANSMISSION SERVICES CORPORATION",
			wantOK:        true,
			wantTDU:       "CITY OF SAN ANTONIO ACTING BY AND THROUGH CITY PUBLIC SERVICE BOARD (CPS ENERGY)",
			wantGenerator: "LCRA TRANSMISSIN SERVICES CORPORATION",
			wantKind:      puct.KindInterconnectionAgreement,
			wantConf:      puct.ConfidenceMedium,
			wantAmendment: true,
			wantAmendNum:  5, // "FIFTH AMENDMENTTO" — a real missing-space typo
			wantAmbiguous: true,
		},
		{
			name:          "among with three parties",
			description:   "FIRST AMENDED AND RESTATED INTERCONNECTION AGREEMENT AMONG AEP TEXAS NORTH COMPANY, CONCHO VALLEY ELECTRIC COOPERATIVE, INC AND GOLDEN SPREAD ELECTRIC COOPERATIVE, INC",
			filingParty:   "AEP TEXAS NORTH COMPANY",
			wantOK:        true,
			wantTDU:       "AEP TEXAS NORTH COMPANY, CONCHO VALLEY ELECTRIC COOPERATIVE, INC",
			wantGenerator: "GOLDEN SPREAD ELECTRIC COOPERATIVE, INC",
			wantKind:      puct.KindInterconnectionAgreement,
			wantConf:      puct.ConfidenceHigh,
			wantAmendment: true,
			wantAmendNum:  1,
		},
		{
			name:          "short utility name",
			description:   "INTERCONNECTION AGREEMENT BETWEEN ONCOR AND GUNSIGHT MOUNTAIN WIND ENERGY, LLC",
			filingParty:   "ONCOR ELECTRIC DELIVERY COMPANY LLC",
			wantOK:        true,
			wantTDU:       "ONCOR",
			wantGenerator: "GUNSIGHT MOUNTAIN WIND ENERGY, LLC",
			wantKind:      puct.KindInterconnectionAgreement,
			wantConf:      puct.ConfidenceHigh,
		},
		{
			name:          "amendment no N",
			description:   "AMENDMENT NO. 1 TO THE INTERCONNECTION AGREEMENT BETWEEN LCRA AND LCRA TRANSMISSION",
			filingParty:   "LCRA",
			wantOK:        true,
			wantTDU:       "LCRA",
			wantGenerator: "LCRA TRANSMISSION",
			wantKind:      puct.KindInterconnectionAgreement,
			wantConf:      puct.ConfidenceHigh,
			wantAmendment: true,
			wantAmendNum:  1,
		},
		{
			name:          "ordinal word amendment with no counterparty named",
			description:   "AMENDMENT ONE TO ERCOT STANDARD GENERATION INTERCONNECTION AGREEMENT",
			filingParty:   "CENTERPOINT ENERGY",
			wantOK:        true,
			wantTDU:       "CENTERPOINT ENERGY",
			wantGenerator: "",
			wantKind:      puct.KindSGIA,
			wantConf:      puct.ConfidenceLow,
			wantAmendment: true,
			wantAmendNum:  1,
		},
		{
			name:          "second amended and restated",
			description:   "SECOND AMENDED AND RESTATED ERCOT STANDARD GENERATION INTERCONNECTION AGREEMENT BETWEEN AEP TEXAS CENTRAL COMPANY AND LA PALOMA ENERGY CENTER, LLC",
			filingParty:   "TCC",
			wantOK:        true,
			wantTDU:       "AEP TEXAS CENTRAL COMPANY",
			wantGenerator: "LA PALOMA ENERGY CENTER, LLC",
			wantKind:      puct.KindSGIA,
			wantConf:      puct.ConfidenceHigh,
			wantAmendment: true,
			wantAmendNum:  2,
		},
		{
			name:          "with form takes the utility from the filing party",
			description:   "GENERATION INTERCONNECTION AGREEMENT WITH ROUTE 66 WIND POWER LLC",
			filingParty:   "SHARYLAND UTILITIES, L.P.",
			wantOK:        true,
			wantTDU:       "SHARYLAND UTILITIES, L.P.",
			wantGenerator: "ROUTE 66 WIND POWER LLC",
			wantKind:      puct.KindGenerationIA,
			wantConf:      puct.ConfidenceMedium,
		},
		{
			name:          "w slash contraction",
			description:   "INTERCONNECTION AGREEMENT W/TEXAS GULF WIND, LLC",
			filingParty:   "AEP TCC",
			wantOK:        true,
			wantTDU:       "AEP TCC",
			wantGenerator: "TEXAS GULF WIND, LLC",
			wantKind:      puct.KindInterconnectionAgreement,
			wantConf:      puct.ConfidenceMedium,
		},
		{
			name:          "dash abbreviation form",
			description:   "BRAZOS ELECTRIC-WOLF RIDGE ERCOT STANDARD GENERATION INTERCONNECTION AGREEMENT",
			filingParty:   "BRAZOS ELECTRIC POWER COOPERATIVE, INC.",
			wantOK:        true,
			wantTDU:       "BRAZOS ELECTRIC",
			wantGenerator: "WOLF RIDGE",
			wantKind:      puct.KindSGIA,
			wantConf:      puct.ConfidenceLow,
		},
		{
			name:          "dash abbreviation with SGIA suffix",
			description:   "ETT-Inertia Project LLC ERCOT SGIA",
			filingParty:   "ELECTRIC TRANSMISSION TEXAS LLC",
			wantOK:        true,
			wantTDU:       "ETT",
			wantGenerator: "Inertia Project LLC",
			wantKind:      puct.KindSGIA,
			wantConf:      puct.ConfidenceLow,
		},
		{
			name: "parties listed generator first are reordered",
			// The source does not guarantee TDU-first order.
			description:   "FIRST AMENDMENT TO THE GENERATION INTERCONNECTION AGREEMENT BETWEEN FPL ENERGY UPTON WIND IV, L.P. AND LCRA TRANSMISSION SERVICES CORP",
			filingParty:   "FPL ENERGY UPTON WIND IV, LP",
			wantOK:        true,
			wantTDU:       "LCRA TRANSMISSION SERVICES CORP",
			wantGenerator: "FPL ENERGY UPTON WIND IV, L.P.",
			wantKind:      puct.KindGenerationIA,
			wantConf:      puct.ConfidenceHigh,
			wantAmendment: true,
			wantAmendNum:  1,
			wantSwapped:   true,
		},
		{
			name:          "daily feed row with trailing dash project name",
			description:   "ERCOT Standard Generation Interconnection Agreement (SGIA) between CenterPoint Energy Houston Electric, LLC and EmberGreen Energy Center LLC - EmberGreen Energy Center",
			filingParty:   "CENTERPOINT ENERGY HOUSTON ELECTRIC, LLC",
			wantOK:        true,
			wantTDU:       "CenterPoint Energy Houston Electric, LLC",
			wantGenerator: "EmberGreen Energy Center LLC",
			wantProject:   "EmberGreen Energy Center",
			wantKind:      puct.KindSGIA,
			wantConf:      puct.ConfidenceHigh,
		},
		{
			name:          "daily feed row with parenthetical project",
			description:   "Standard Generation Interconnection Agreement between Oncor Electric Delivery Company LLC and IP Roman, LLC (Aurelius 2 Solar)",
			filingParty:   "ONCOR ELECTRIC DELIVERY COMPANY LLC",
			wantOK:        true,
			wantTDU:       "Oncor Electric Delivery Company LLC",
			wantGenerator: "IP Roman, LLC",
			wantProject:   "Aurelius 2 Solar",
			wantKind:      puct.KindSGIA,
			wantConf:      puct.ConfidenceHigh,
		},

		// --- must NOT parse as agreements ---
		{
			name:        "complaint is not an agreement",
			description: "SUPPLEMENTARY COMPLAINT",
			filingParty: "B.F. HICKS ATTORNEY AT LAW",
			wantOK:      false,
		},
		{
			name:        "docket control number request form is not an agreement",
			description: "CONTROL NUMBER REQUEST FORM RE: INFORMATIONAL FILING OF ERCOT INTERCONNECTION AGREEMENTS PURSUANT TO SUBST. R. §25.195(e)",
			filingParty: "PUC ELECTRIC INDUSTRY OVERSIGHT",
			wantOK:      false,
		},
		{
			name: "administrative move containing AND is not an agreement",
			// Contains " AND " and would split cleanly; the gate is what stops
			// it, not the splitter.
			description: "MOVED TO PROJECT NO. 30240, SEE ITEM # 763 -- WORKFORCE AND SUPPLIER DIVERSITY WORKFORCE DIVERSITY REPORT FOR 2007",
			filingParty: "CENTRAL RECORDS",
			wantOK:      false,
		},
		{
			name:        "empty description",
			description: "",
			filingParty: "ONCOR",
			wantOK:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := puct.ParseSGIA(tt.description, tt.filingParty)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (got %+v)", ok, tt.wantOK, got)
			}
			if !tt.wantOK {
				return
			}
			if got.TDU != tt.wantTDU {
				t.Errorf("TDU = %q, want %q", got.TDU, tt.wantTDU)
			}
			if got.Generator != tt.wantGenerator {
				t.Errorf("Generator = %q, want %q", got.Generator, tt.wantGenerator)
			}
			if got.ProjectName != tt.wantProject {
				t.Errorf("ProjectName = %q, want %q", got.ProjectName, tt.wantProject)
			}
			if got.Kind != tt.wantKind {
				t.Errorf("Kind = %q, want %q", got.Kind, tt.wantKind)
			}
			if got.Confidence != tt.wantConf {
				t.Errorf("Confidence = %q, want %q", got.Confidence, tt.wantConf)
			}
			if got.IsAmendment != tt.wantAmendment {
				t.Errorf("IsAmendment = %v, want %v", got.IsAmendment, tt.wantAmendment)
			}
			if got.AmendmentNumber != tt.wantAmendNum {
				t.Errorf("AmendmentNumber = %d, want %d (form %q)",
					got.AmendmentNumber, tt.wantAmendNum, got.AmendmentForm)
			}
			if got.Ambiguous != tt.wantAmbiguous {
				t.Errorf("Ambiguous = %v, want %v", got.Ambiguous, tt.wantAmbiguous)
			}
			if got.Swapped != tt.wantSwapped {
				t.Errorf("Swapped = %v, want %v", got.Swapped, tt.wantSwapped)
			}
			if got.MatchedPattern == "" {
				t.Error("MatchedPattern is empty; every accepted parse must name its rule")
			}
		})
	}
}

func TestParseOrdinal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want int
		ok   bool
	}{
		{"first", 1, true}, {"FIRST", 1, true}, {"Second", 2, true},
		{"third", 3, true}, {"fourth", 4, true}, {"fifth", 5, true},
		{"sixth", 6, true}, {"seventh", 7, true}, {"eighth", 8, true},
		{"ninth", 9, true}, {"tenth", 10, true},
		{"one", 1, true}, {"two", 2, true}, {"ten", 10, true},
		{"2nd", 2, true}, {"3RD", 3, true}, {"4th", 4, true}, {"7", 7, true},
		{"", 0, false}, {"eleventy", 0, false}, {"0", 0, false}, {"-1", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, ok := puct.ParseOrdinal(tt.in)
			if got != tt.want || ok != tt.ok {
				t.Errorf("ParseOrdinal(%q) = (%d, %v), want (%d, %v)", tt.in, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestIsTDU(t *testing.T) {
	t.Parallel()
	utilities := []string{
		"Oncor Electric Delivery Company LLC", "CENTERPOINT ENERGY HOUSTON ELECTRIC, LLC",
		"AEP Texas Inc.", "ELECTRIC TRANSMISSION TEXAS, LLC",
		"LCRA TRANSMISSION SERVICES CORP", "Sharyland Utilities, L.P.",
	}
	generators := []string{
		"BT Cantwell Solar, LLC", "GUNSIGHT MOUNTAIN WIND ENERGY, LLC",
		"IP Roman, LLC", "GOLDEN SPREAD ELECTRIC COOPERATIVE, INC", "",
	}
	for _, u := range utilities {
		if !puct.IsTDU(u) {
			t.Errorf("IsTDU(%q) = false, want true", u)
		}
	}
	for _, g := range generators {
		if puct.IsTDU(g) {
			t.Errorf("IsTDU(%q) = true, want false", g)
		}
	}
}

// A parser that is not deterministic cannot back an idempotent RecordID.
func TestParseSGIA_isDeterministic(t *testing.T) {
	t.Parallel()
	const d = "ERCOT STANDARD GENERATION INTERCONNECTION AGREEMENT BETWEEN ELECTRIC TRANSMISSION TEXAS, LLC AND BRP SEINE BESS LLC (BRP Seine BESS Project)"
	first, ok := puct.ParseSGIA(d, "ELECTRIC TRANSMISSION TEXAS, LLC")
	if !ok {
		t.Fatal("expected a parse")
	}
	for i := 0; i < 50; i++ {
		got, ok := puct.ParseSGIA(d, "ELECTRIC TRANSMISSION TEXAS, LLC")
		if !ok || got != first {
			t.Fatalf("iteration %d differed: %+v vs %+v", i, got, first)
		}
	}
}

func FuzzParseSGIA_neverPanics(f *testing.F) {
	f.Add("ERCOT SGIA between A LLC and B LLC (P)", "PARTY")
	f.Add("AMENDMENT NO. 2 TO THE INTERCONNECTION AGREEMENT BETWEEN X AND Y", "")
	f.Add("(((", "")
	f.Add("\"\"\" and and and ", "x")
	f.Add("W/", "p")
	f.Add("-", "")
	f.Fuzz(func(t *testing.T, desc, party string) {
		_, _ = puct.ParseSGIA(desc, party)
	})
}
