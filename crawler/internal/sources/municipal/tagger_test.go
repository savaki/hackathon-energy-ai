package municipal_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/municipal"
)

func TestDeriveEnergyRelevance_tagTable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		parts       []string
		wantTags    []string
		wantMatched []string // nil means "don't assert the evidence list"
	}{
		{
			name:     "data center with generator and megawatts",
			parts:    []string{"New 3.5 MW data center shell with backup generator"},
			wantTags: []string{municipal.TagDataCenter, municipal.TagGenerator, municipal.TagHighPower},
		},
		{
			// The live row 2026-086704 BP that motivated the tagger.
			name:        "bare generator",
			parts:       []string{"T-20 Generator   [QT]", "New"},
			wantTags:    []string{municipal.TagGenerator},
			wantMatched: []string{"generator"},
		},
		{
			name:     "large service and switchgear",
			parts:    []string{"Install 2000 amp service and new switchgear"},
			wantTags: []string{municipal.TagLargeElecService, municipal.TagSwitchgear},
		},
		{
			// Live row 2026-081705 EP: a 200 amp upgrade is a shop, not a
			// substation — but its future-generator ATS still tags generator,
			// which is the ranking behaviour we want.
			name:     "small service below the amp floor",
			parts:    []string{"upgrade overhead service to 200 amp. Install 200 amp ATS as main breaker for future generator."},
			wantTags: []string{municipal.TagGenerator},
		},
		{
			name:     "kva transformer",
			parts:    []string{"set 1500 kVA transformer on pad"},
			wantTags: []string{municipal.TagHighPower, municipal.TagTransformer},
		},
		{
			name:     "kva below floor",
			parts:    []string{"replace 75 kva transformer"},
			wantTags: []string{municipal.TagTransformer},
		},
		{
			name:        "bess collapses overlapping evidence",
			parts:       []string{"battery energy storage system (BESS)"},
			wantTags:    []string{municipal.TagBatteryStorage},
			wantMatched: []string{"battery", "bess", "energy storage"},
		},
		{
			name:     "chiller plant",
			parts:    []string{"central chiller plant expansion"},
			wantTags: []string{municipal.TagChillerPlant},
		},
		{
			name:     "substation adjacency",
			parts:    []string{"grading and foundations adjacent to existing substation"},
			wantTags: []string{municipal.TagSubstation},
		},
		{
			// Negation is invisible to keyword matching — deliberately so;
			// see the EnergyRelevance doc. Verified live in a Verizon
			// fiber-hut description.
			name:     "negated mention still tags",
			parts:    []string{"No backup batteries or generator proposed."},
			wantTags: []string{municipal.TagBatteryStorage, municipal.TagGenerator},
		},
		{
			name:  "plain commercial remodel",
			parts: []string{"Interior non-structural demolition", "Interior Demo Non-Structural"},
		},
		{
			name:  "amp inside amphitheater is not an ampacity",
			parts: []string{"3000 amphitheater seats"},
		},
		{
			name:  "mw inside a word is not megawatts",
			parts: []string{"1200 mwbe participation"},
		},
		{
			name:     "no space before unit",
			parts:    []string{"5mw solar canopy"},
			wantTags: []string{municipal.TagHighPower},
		},
		{
			name:  "empty input",
			parts: []string{"", ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := municipal.DeriveEnergyRelevance(tt.parts...)
			if !slices.Equal(got.Tags, tt.wantTags) {
				t.Errorf("Tags = %q, want %q", got.Tags, tt.wantTags)
			}
			if tt.wantMatched != nil && !slices.Equal(got.Matched, tt.wantMatched) {
				t.Errorf("Matched = %q, want %q", got.Matched, tt.wantMatched)
			}
			if len(got.Tags) > 0 && len(got.Matched) == 0 {
				t.Error("tags fired with no matched evidence; an unauditable tag is not usable")
			}
			if got.Relevant() != (len(tt.wantTags) > 0) {
				t.Errorf("Relevant() = %v, want %v", got.Relevant(), len(tt.wantTags) > 0)
			}
			if !slices.IsSorted(got.Tags) || !slices.IsSorted(got.Matched) {
				t.Errorf("output not sorted: tags %q matched %q — content hashes would churn", got.Tags, got.Matched)
			}
		})
	}
}

// Determinism is load-bearing: the tag block is part of the payload, so an
// order-unstable result would make every re-crawl look like a change.
func TestDeriveEnergyRelevance_deterministic(t *testing.T) {
	t.Parallel()
	in := "2500 kVA transformer, 4000A switchgear, BESS container, backup generator, data center hall"
	first := municipal.DeriveEnergyRelevance(in)
	for range 20 {
		if got := municipal.DeriveEnergyRelevance(in); !reflect.DeepEqual(got, first) {
			t.Fatalf("non-deterministic output: %+v vs %+v", got, first)
		}
	}
}
