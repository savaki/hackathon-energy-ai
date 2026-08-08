package conferences_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/conferences"
)

func TestDeriveTopicSignals(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		texts []string
		want  []string
	}{
		{name: "nothing matches", texts: []string{"Welcome reception"}, want: []string{}},
		{
			name:  "singular data centre",
			texts: []string{"Powering the data centre boom"},
			want:  []string{conferences.TopicDataCentre},
		},
		{
			name:  "plural, which a bare word boundary would miss",
			texts: []string{"Decarbonising power, LNG & data centres"},
			want:  []string{conferences.TopicDataCentre},
		},
		{
			name:  "American spelling",
			texts: []string{"Catering to Data Center Power Generation Needs"},
			want:  []string{conferences.TopicDataCentre},
		},
		{
			name:  "closed compound",
			texts: []string{"Datacentre load growth"},
			want:  []string{conferences.TopicDataCentre, conferences.TopicLargeLoad},
		},
		{
			name:  "behind the meter, spaced and hyphenated",
			texts: []string{"A behind-the-meter solution", "behind the meter economics"},
			want:  []string{conferences.TopicBehindTheMeter},
		},
		{
			name:  "the BTM abbreviation as a whole word",
			texts: []string{`"A-La-Carte" to a Holistic BTM solution`},
			want:  []string{conferences.TopicBehindTheMeter},
		},
		{
			name:  "gas to power",
			texts: []string{"Gas-to-power in emerging markets"},
			want:  []string{conferences.TopicGasToPower},
		},
		{
			name:  "combined cycle counts as gas to power",
			texts: []string{"Co-Optimizing Combined Cycle Operations"},
			want:  []string{conferences.TopicGasToPower},
		},
		{
			name:  "interconnection",
			texts: []string{"Interconnection queue reform"},
			want:  []string{conferences.TopicInterconnection},
		},
		{
			name:  "several signals at once, sorted and unique",
			texts: []string{"AI, data centres and the interconnection queue reform", "Data Center Zone"},
			want: []string{
				conferences.TopicAICompute, conferences.TopicDataCentre, conferences.TopicInterconnection,
			},
		},
		{
			name:  "HTML is stripped before matching",
			texts: []string{"<p>Behind-the-meter&nbsp;generation</p>"},
			want:  []string{conferences.TopicBehindTheMeter},
		},
		{
			name:  "tags become spaces so a phrase is not welded together",
			texts: []string{"data<br>centres"},
			want:  []string{conferences.TopicDataCentre},
		},

		// The negatives matter more than the positives: a substring match on
		// "AI" or "BTM" fires on most of the corpus and makes the field useless.
		{name: "AI inside a word does not match", texts: []string{"The chain of said detail remains"}, want: []string{}},
		{name: "AI inside Bahrain does not match", texts: []string{"Bahrain and Ukraine"}, want: []string{}},
		{name: "BTM inside a word does not match", texts: []string{"a subtmerged cable"}, want: []string{}},
		{name: "empty input", texts: nil, want: []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := conferences.DeriveTopicSignals(tt.texts...)
			if !got.Derived {
				t.Error("Derived = false; it must always be true so a reader cannot mistake this for published data")
			}
			if got.RuleSet != conferences.TopicRuleSet {
				t.Errorf("RuleSet = %q, want %q", got.RuleSet, conferences.TopicRuleSet)
			}
			if !slices.Equal(got.Matched, tt.want) {
				t.Errorf("Matched = %v, want %v", got.Matched, tt.want)
			}
			if !slices.IsSorted(got.Matched) {
				t.Errorf("Matched = %v, want sorted so the content hash is stable", got.Matched)
			}
		})
	}
}

// The empty case must serialise as [] rather than null, or an unchanged session
// hashes two different ways depending on whether anything matched.
func TestDeriveTopicSignals_emptyMatchesSerialiseAsAnArray(t *testing.T) {
	t.Parallel()

	b, err := json.Marshal(conferences.DeriveTopicSignals("Welcome reception"))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `{"derived":true,"rule_set":"` + conferences.TopicRuleSet + `","matched":[]}`
	if string(b) != want {
		t.Errorf("marshalled = %s, want %s", b, want)
	}
}
