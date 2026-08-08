package counties_test

import (
	"reflect"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/counties"
)

func TestDeriveEnergySignals(t *testing.T) {
	tests := []struct {
		name    string
		texts   []string
		signals []string
		terms   []string // nil means "don't assert terms beyond emptiness matching signals"
	}{
		// Positives — every phrase family fires on realistic agenda language.
		{
			name:    "data center",
			texts:   []string{"Negotiation of an economic development agreement for a proposed data center campus"},
			signals: []string{counties.SignalDataCenter},
			terms:   []string{"data center"},
		},
		{
			name:    "data centres plural and hyphenated",
			texts:   []string{"impact of hyperscale data-centres on regional load"},
			signals: []string{counties.SignalDataCenter},
			terms:   []string{"data centre", "hyperscale"},
		},
		{
			name:    "reinvestment zone via TIRZ long form",
			texts:   []string{"City of Houston Tax Increment Reinvestment Zone (TIRZ) Number Twenty-Four"},
			signals: []string{counties.SignalTaxIncentive},
			terms:   []string{"reinvestment zone"},
		},
		{
			name:    "chapter 312 tax abatement",
			texts:   []string{"Public hearing on a Chapter 312 tax abatement agreement with Sierra Compute LLC"},
			signals: []string{counties.SignalTaxIncentive},
			terms:   []string{"Chapter 312", "tax abatement"},
		},
		{
			name:    "chapter 381 agreement",
			texts:   []string{"Consideration of a Chapter 381 economic development agreement"},
			signals: []string{counties.SignalTaxIncentive},
			terms:   []string{"Chapter 381"},
		},
		{
			name:    "road use agreement",
			texts:   []string{"Approval of a road use agreement governing haul routes in Precinct 2"},
			signals: []string{counties.SignalRoadUse},
			terms:   []string{"haul route", "road use agreement"},
		},
		{
			name:    "substation with kV rating",
			texts:   []string{"easement for a 345 kV transmission line to the Bluebonnet substation"},
			signals: []string{counties.SignalGridInfrastructure},
			terms:   []string{"kV rating", "substation", "transmission line"},
		},
		{
			name:    "interconnection",
			texts:   []string{"update on the generation interconnection request"},
			signals: []string{counties.SignalInterconnection},
		},
		{
			name:    "battery storage and megawatts",
			texts:   []string{"a 100 MW battery energy storage system"},
			signals: []string{counties.SignalGeneration, counties.SignalMegawatt},
			terms:   []string{"MW figure", "battery energy storage", "energy storage system"},
		},
		{
			name:    "megawatt spelled out",
			texts:   []string{"a 700-megawatt gas-fired power plant"},
			signals: []string{counties.SignalGeneration, counties.SignalMegawatt},
		},
		{
			name:    "water supply agreement",
			texts:   []string{"Approval of a water supply agreement with the West Harris County Regional Water Authority"},
			signals: []string{counties.SignalWaterAgreement},
			terms:   []string{"water supply agreement"},
		},
		{
			name:    "match in a later text not just the first",
			texts:   []string{"Agenda item 12", "", "Groundwater Reduction Plan amendment"},
			signals: []string{counties.SignalWaterAgreement},
		},

		// Negatives — every one of these phrases was observed live in Harris
		// County agendas on 2026-08-08 and must NOT fire. Precision is the
		// product here: a tag that fires on nuisance abatements is worse than
		// no tag.
		{name: "nuisance abatement is not a tax abatement",
			texts: []string{"Order to Abate a Public Nuisance under the Neighborhood Nuisance Abatement Program"}},
		{name: "lead paint abatement is not a tax abatement",
			texts: []string{"FY2026 Community Development Block Grant Lead-Based Paint Abatement Program"}},
		{name: "MWBE goals are not megawatts",
			texts: []string{"at a cost of $1,052,928 (230250), Justification for 0% MWBE Participation Goal"}},
		{name: "MW needs a number",
			texts: []string{"transfer to the MW annex building"}},
		{name: "water line easement is not a water deal",
			texts: []string{"sale of a 0.0742-acre water line easement to the North Harris County Regional Water Authority"}},
		{name: "bottled water is not a water deal",
			texts: []string{"renewal option with Blue Triton Brands for steam distilled, drinking bottled water"}},
		{name: "development agreement alone is not a signal",
			texts: []string{"Approval of a development agreement for the Cypress Meadows subdivision"}},
		{name: "road repairs without an agreement",
			texts: []string{"road and bridge fund transfer for pothole repair in Precinct 1"}},
		{name: "solar park lighting is not a solar farm",
			texts: []string{"installation and maintenance of solar lighting for various parks for Precinct 3"}},
		{name: "empty input", texts: []string{""}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := counties.DeriveEnergySignals(tt.texts...)
			if !got.Derived {
				t.Fatal("Derived must always be true")
			}
			if got.RuleSet != counties.EnergyRuleSet {
				t.Fatalf("RuleSet = %q, want %q", got.RuleSet, counties.EnergyRuleSet)
			}
			wantSignals := tt.signals
			if wantSignals == nil {
				wantSignals = []string{}
			}
			if !reflect.DeepEqual(got.Signals, wantSignals) {
				t.Errorf("Signals = %v, want %v (terms: %v)", got.Signals, wantSignals, got.Terms)
			}
			if got.Matched() != (len(wantSignals) > 0) {
				t.Errorf("Matched() = %v with signals %v", got.Matched(), got.Signals)
			}
			if len(wantSignals) == 0 && len(got.Terms) != 0 {
				t.Errorf("no signals but terms %v", got.Terms)
			}
			if len(wantSignals) > 0 && len(got.Terms) == 0 {
				t.Errorf("signals %v fired with no terms — the evidence list is the contract", got.Signals)
			}
			if tt.terms != nil && !reflect.DeepEqual(got.Terms, tt.terms) {
				t.Errorf("Terms = %v, want %v", got.Terms, tt.terms)
			}
		})
	}
}

// TestEnergySignalsStableShape pins the JSON shape a consumer sees: empty
// matches serialise as [] not null, so an unchanged item's content hash is
// stable and the field always round-trips as an array.
func TestEnergySignalsStableShape(t *testing.T) {
	got := counties.DeriveEnergySignals("routine minutes approval")
	if got.Signals == nil || got.Terms == nil {
		t.Fatalf("empty result must carry non-nil slices, got signals=%v terms=%v", got.Signals, got.Terms)
	}
}
