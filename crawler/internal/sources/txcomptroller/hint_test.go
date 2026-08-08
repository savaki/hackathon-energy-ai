package txcomptroller_test

import (
	"strings"
	"testing"

	tx "github.com/matt/energy-crawler/internal/sources/txcomptroller"
)

func TestDeriveProjectTypeHint_venueIsTheStrongestEvidence(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		venue       tx.TableName
		projectName string
		text        string
		wantType    tx.ProjectType
		wantConf    tx.Confidence
		wantExclude []tx.ProjectType
		reasonHas   string
	}{
		{
			// The whole point of the derivation: JETI cannot fund a data centre,
			// so filing there is evidence about what the project is not.
			name:        "JETI excludes data centers by statute even with no other evidence",
			venue:       tx.TableJETI,
			projectName: "Summit Next Gen, LLC",
			wantType:    tx.ProjectTypeUnknown,
			wantConf:    tx.ConfidenceHigh,
			wantExclude: []tx.ProjectType{tx.ProjectTypeDataCenter},
			reasonHas:   "statutorily excludes data centers",
		},
		{
			name:        "JETI plus generation keywords is high confidence",
			venue:       tx.TableJETI,
			projectName: "Permian Basin Peaker LLC",
			text:        "combined cycle generating facility",
			wantType:    tx.ProjectTypeGeneration,
			wantConf:    tx.ConfidenceHigh,
			wantExclude: []tx.ProjectType{tx.ProjectTypeDataCenter},
			reasonHas:   "dispatchable generation",
		},
		{
			// The live fixture that proves the thesis.
			name:        "reinvestment zone named for a data center",
			venue:       tx.TableReinvestmentZone,
			projectName: "Kent County DC RZ 2026 Reinvestment Zone",
			wantType:    tx.ProjectTypeDataCenter,
			wantConf:    tx.ConfidenceLow,
			reasonHas:   "dc rz",
		},
		{
			name:        "explicit data center wording in a chapter 380 scope",
			venue:       tx.TableCh380,
			projectName: "Anonymous Holdings LLC",
			text:        "Development of a hyperscale data center campus",
			wantType:    tx.ProjectTypeDataCenter,
			wantConf:    tx.ConfidenceMedium,
			reasonHas:   "data center",
		},
		{
			name:        "chapter 312 solar project",
			venue:       tx.TableAbatement,
			projectName: "Blue Ridge Solar LLC",
			text:        "photovoltaic generating facility",
			wantType:    tx.ProjectTypeGeneration,
			wantConf:    tx.ConfidenceMedium,
		},
		{
			name:        "manufacturing",
			venue:       tx.TableCh380,
			projectName: "Lone Star Semiconductor Fabrication",
			wantType:    tx.ProjectTypeManufacturing,
			wantConf:    tx.ConfidenceMedium,
		},
		{
			name:        "clearly not an energy project",
			venue:       tx.TableCh380,
			projectName: "Zaidee Silwad INC",
			text:        "Sales tax rebate for a new grocery store and restaurant",
			wantType:    tx.ProjectTypeOther,
			wantConf:    tx.ConfidenceMedium,
		},
		{
			name:        "no evidence at all",
			venue:       tx.TableCh380,
			projectName: "Acme Holdings LLC",
			wantType:    tx.ProjectTypeUnknown,
			wantConf:    tx.ConfidenceNone,
		},
		{
			// A contradiction must be reported, not resolved silently.
			name:        "data center wording inside JETI is contradictory",
			venue:       tx.TableJETI,
			projectName: "Panhandle Data Center LLC",
			wantType:    tx.ProjectTypeUnknown,
			wantConf:    tx.ConfidenceLow,
			wantExclude: []tx.ProjectType{tx.ProjectTypeDataCenter},
			reasonHas:   "contradictory evidence",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tx.DeriveProjectTypeHint(tc.venue, tc.projectName, tc.text)
			if got.Type != tc.wantType {
				t.Errorf("Type = %q, want %q (reasons: %v)", got.Type, tc.wantType, got.Reasons)
			}
			if got.Confidence != tc.wantConf {
				t.Errorf("Confidence = %q, want %q (reasons: %v)", got.Confidence, tc.wantConf, got.Reasons)
			}
			if got.Venue != tc.venue {
				t.Errorf("Venue = %q, want %q", got.Venue, tc.venue)
			}
			if len(got.Excluded) != len(tc.wantExclude) {
				t.Errorf("Excluded = %v, want %v", got.Excluded, tc.wantExclude)
			}
			for i, want := range tc.wantExclude {
				if i < len(got.Excluded) && got.Excluded[i] != want {
					t.Errorf("Excluded[%d] = %q, want %q", i, got.Excluded[i], want)
				}
			}
			if tc.reasonHas != "" {
				joined := strings.ToLower(strings.Join(got.Reasons, " | "))
				if !strings.Contains(joined, strings.ToLower(tc.reasonHas)) {
					t.Errorf("reasons %q do not mention %q", joined, tc.reasonHas)
				}
			}
			// A classification a human cannot audit is not usable evidence.
			if got.Type != tx.ProjectTypeUnknown && len(got.Reasons) == 0 {
				t.Error("a non-unknown classification must carry its reasoning")
			}
		})
	}
}

func TestDeriveProjectTypeHint_isDeterministic(t *testing.T) {
	t.Parallel()
	// Reason strings feed the payload and therefore the content hash. Map
	// iteration order must not leak into them or every record looks changed on
	// every crawl.
	const name = "Solar Wind Battery Data Center Manufacturing Plant"
	first := tx.DeriveProjectTypeHint(tx.TableCh380, name, "steel refinery turbine")
	for range 50 {
		got := tx.DeriveProjectTypeHint(tx.TableCh380, name, "steel refinery turbine")
		if got.Type != first.Type || strings.Join(got.Reasons, "|") != strings.Join(first.Reasons, "|") {
			t.Fatalf("hint is not deterministic:\n%+v\n%+v", first, got)
		}
	}
}

func TestDeriveProjectTypeHint_unknownVenueDoesNotPanic(t *testing.T) {
	t.Parallel()
	got := tx.DeriveProjectTypeHint("not-a-table", "Some Solar LLC", "")
	if got.Type != tx.ProjectTypeGeneration {
		t.Errorf("Type = %q, want generation from the keyword alone", got.Type)
	}
	if len(got.Excluded) != 0 {
		t.Errorf("an unknown venue must not claim a statutory exclusion: %v", got.Excluded)
	}
}
