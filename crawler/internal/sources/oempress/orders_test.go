package oempress_test

import (
	"reflect"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/oempress"
)

func TestDeriveOrderSignals_table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		texts   []string
		matched []string
		mw      []float64
	}{
		{
			name: "aeroderivative order with MW figure",
			texts: []string{
				"Hawaiian Electric orders GE Vernova aeroderivative packages",
				"secured a contract to supply six LM6000VELOX aeroderivative package units. " +
					"This project is expected to add over 250 megawatts (MW) of firm power.",
			},
			matched: []string{"contract", "gas_turbine", "order"},
			mw:      []float64{250},
		},
		{
			name: "combined-cycle plant with GW converted",
			texts: []string{
				"Siemens Energy to increase Oman's energy production by 20 percent",
				"With a planned capacity of nearly 2.6 gigawatts, the two combined-cycle power plants " +
					"will increase capacity. Scope includes six F-class gas turbines and six generators.",
			},
			matched: []string{"combined_cycle", "gas_turbine"},
			mw:      []float64{2600},
		},
		{
			name:    "FID spelled out and abbreviated",
			texts:   []string{"The consortium reached FID after the final investment decision review."},
			matched: []string{"fid"},
			mw:      []float64{},
		},
		{
			name:    "lower-case fid alone does not fire",
			texts:   []string{"the fiddle player performed"},
			matched: []string{},
			mw:      []float64{},
		},
		{
			name:    "HRSG and transformer vocabulary",
			texts:   []string{"Two HRSGs and four transformers were awarded to the plant."},
			matched: []string{"award", "hrsg", "transformer"},
			mw:      []float64{},
		},
		{
			name:    "heat recovery steam generator spelled out",
			texts:   []string{"a heat recovery steam generator for the site"},
			matched: []string{"hrsg"},
			mw:      []float64{},
		},
		{
			name:    "data centre both spellings and hyperscale",
			texts:   []string{"powering data centers, a data-centre campus and hyperscale load"},
			matched: []string{"data_center"},
			mw:      []float64{},
		},
		{
			name:    "MWh is an energy, not a capacity",
			texts:   []string{"the battery delivers 400 MWh across the day"},
			matched: []string{},
			mw:      []float64{},
		},
		{
			name:    "thousands separator and decimal parsed, duplicates dropped",
			texts:   []string{"a 1,634 MW programme; phase one adds 163.4 MW and phase two 163.4 MW"},
			matched: []string{},
			mw:      []float64{1634, 163.4},
		},
		{
			name:    "hyphenated unit attaches",
			texts:   []string{"a 500-MW combined cycle facility"},
			matched: []string{"combined_cycle"},
			mw:      []float64{500},
		},
		{
			name:    "HTML survives because input is stripped first",
			texts:   []string{"<p>an <strong>order</strong> for gas&nbsp;turbines</p>"},
			matched: []string{"gas_turbine", "order"},
			mw:      []float64{},
		},
		{
			name:    "nothing at all",
			texts:   []string{"quarterly dividend declared"},
			matched: []string{},
			mw:      []float64{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := oempress.DeriveOrderSignals(tt.texts...)
			if !got.Derived {
				t.Error("Derived = false; it must always be true")
			}
			if got.RuleSet != oempress.OrderRuleSet {
				t.Errorf("RuleSet = %q, want %q", got.RuleSet, oempress.OrderRuleSet)
			}
			if got.Matched == nil {
				t.Error("Matched is nil; it must be an empty slice so the JSON is stable")
			}
			if !reflect.DeepEqual(got.Matched, tt.matched) {
				t.Errorf("Matched = %v, want %v", got.Matched, tt.matched)
			}
			if got.CapacityMW == nil {
				t.Error("CapacityMW is nil; it must be an empty slice so the JSON is stable")
			}
			if !reflect.DeepEqual(got.CapacityMW, tt.mw) {
				t.Errorf("CapacityMW = %v, want %v", got.CapacityMW, tt.mw)
			}
		})
	}
}

func TestDeriveOrderSignals_deterministic(t *testing.T) {
	t.Parallel()
	text := "an order awarded for 2 gas turbines, 3 HRSGs and a 750 MW combined-cycle block at a data center"
	a := oempress.DeriveOrderSignals(text)
	b := oempress.DeriveOrderSignals(text)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("two derivations differ:\n%v\n%v", a, b)
	}
}
