package delimited_test

import (
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/parse/delimited"
)

func TestParseSpeakers_companyNameContainingCommas(t *testing.T) {
	t.Parallel()
	// The verified real-world trap: the company name has its own comma. A
	// naive strings.Split on "," produces three bogus speakers.
	const in = "David Roop(Mitsubishi Electric Power Products, Inc.)"
	got := delimited.ParseSpeakers(in)
	if len(got) != 1 {
		t.Fatalf("got %d speakers %v, want 1 — the comma inside the company split the entry", len(got), got)
	}
	if got[0].Name != "David Roop" {
		t.Errorf("Name = %q, want %q", got[0].Name, "David Roop")
	}
	if want := "Mitsubishi Electric Power Products, Inc."; got[0].Company != want {
		t.Errorf("Company = %q, want %q — the comma must stay in the company name", got[0].Company, want)
	}
	// Sanity check that the naive approach really would be wrong, so this test
	// documents why the function exists.
	if n := len(strings.Split(in, ",")); n != 2 {
		t.Errorf("precondition: naive split gives %d parts, expected the trap to be 2", n)
	}
}

func TestParseSpeakers_realWorldShapes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want []delimited.Speaker
	}{
		{
			name: "two speakers, one company has a comma",
			in:   "David Roop(Mitsubishi Electric Power Products, Inc.), Jane Doe(ACME)",
			want: []delimited.Speaker{
				{Name: "David Roop", Company: "Mitsubishi Electric Power Products, Inc."},
				{Name: "Jane Doe", Company: "ACME"},
			},
		},
		{
			name: "three speakers, two companies have commas",
			in:   "A One(Alpha, LLC), B Two(Beta Systems, Inc., a division of Gamma), C Three(Delta)",
			want: []delimited.Speaker{
				{Name: "A One", Company: "Alpha, LLC"},
				{Name: "B Two", Company: "Beta Systems, Inc., a division of Gamma"},
				{Name: "C Three", Company: "Delta"},
			},
		},
		{
			name: "bare name with no company",
			in:   "Solo Speaker",
			want: []delimited.Speaker{{Name: "Solo Speaker"}},
		},
		{
			name: "mix of bare names and companies",
			in:   "Solo Speaker, Paired Person(Utility Co, Inc.)",
			want: []delimited.Speaker{
				{Name: "Solo Speaker"},
				{Name: "Paired Person", Company: "Utility Co, Inc."},
			},
		},
		{
			name: "space before the paren",
			in:   "Spaced Name (Some Company, LP)",
			want: []delimited.Speaker{{Name: "Spaced Name", Company: "Some Company, LP"}},
		},
		{
			name: "nested parentheses inside the company",
			in:   "Nested Person(Big Corp (Europe), Ltd.), Next Person(Small Co)",
			want: []delimited.Speaker{
				{Name: "Nested Person", Company: "Big Corp (Europe), Ltd."},
				{Name: "Next Person", Company: "Small Co"},
			},
		},
		{
			name: "unbalanced open paren keeps the affiliation",
			in:   "Broken Entry(Company Without Close",
			want: []delimited.Speaker{{Name: "Broken Entry", Company: "Company Without Close"}},
		},
		{
			name: "stray close paren does not break later entries",
			in:   "First) Odd, Second(Real Co, Inc.)",
			want: []delimited.Speaker{
				{Name: "First) Odd"},
				{Name: "Second", Company: "Real Co, Inc."},
			},
		},
		{
			name: "semicolon separator",
			in:   "One(A, Inc.); Two(B, LLC)",
			want: []delimited.Speaker{
				{Name: "One", Company: "A, Inc."},
				{Name: "Two", Company: "B, LLC"},
			},
		},
		{
			name: "trailing and doubled commas are dropped",
			in:   "One(A),, Two(B),",
			want: []delimited.Speaker{
				{Name: "One", Company: "A"},
				{Name: "Two", Company: "B"},
			},
		},
		{
			name: "newlines and non-breaking spaces are normalised",
			in:   "Wrapped\nName(Company,\nInc.)",
			want: []delimited.Speaker{{Name: "Wrapped Name", Company: "Company, Inc."}},
		},
		{
			name: "empty company parens",
			in:   "Name Only()",
			want: []delimited.Speaker{{Name: "Name Only"}},
		},
		{
			name: "empty input",
			in:   "",
			want: nil,
		},
		{
			name: "whitespace only",
			in:   "   \n  ",
			want: nil,
		},
		{
			name: "commas only",
			in:   ",,,",
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := delimited.ParseSpeakers(tt.in)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d speakers %+v, want %d %+v", len(got), got, len(tt.want), tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("speaker[%d] = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestSpeaker_stringRoundTrips(t *testing.T) {
	t.Parallel()
	const in = "David Roop(Mitsubishi Electric Power Products, Inc.)"
	got := delimited.ParseSpeakers(in)
	if len(got) != 1 {
		t.Fatalf("got %d speakers", len(got))
	}
	if s := got[0].String(); s != in {
		t.Errorf("String() = %q, want %q", s, in)
	}
	bare := delimited.Speaker{Name: "Solo"}
	if s := bare.String(); s != "Solo" {
		t.Errorf("bare String() = %q, want %q", s, "Solo")
	}
}

func TestSpeakerNames(t *testing.T) {
	t.Parallel()
	got := delimited.SpeakerNames(delimited.ParseSpeakers("A One(Alpha, LLC), B Two(Beta)"))
	want := []string{"A One", "B Two"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("names[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestParseSpeakers_insideADelimitedFile(t *testing.T) {
	t.Parallel()
	// The column arrives inside a pipe file, so the pipe split and the speaker
	// split must not interfere with each other.
	input := "session|speakers\n" +
		"Grid Reliability|David Roop(Mitsubishi Electric Power Products, Inc.), Jane Doe(ACME Utility, LLC)\n" +
		"Storage 101|Solo Speaker\n"
	r, err := delimited.NewPipeReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("NewPipeReader: %v", err)
	}
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	first := delimited.ParseSpeakers(recs[0].Get("speakers"))
	if len(first) != 2 {
		t.Fatalf("row 0 speakers = %+v, want 2", first)
	}
	if first[0].Company != "Mitsubishi Electric Power Products, Inc." {
		t.Errorf("company = %q", first[0].Company)
	}
	second := delimited.ParseSpeakers(recs[1].Get("speakers"))
	if len(second) != 1 || second[0].Name != "Solo Speaker" || second[0].Company != "" {
		t.Errorf("row 1 speakers = %+v", second)
	}
}

func FuzzParseSpeakers_neverPanics(f *testing.F) {
	seeds := []string{
		"David Roop(Mitsubishi Electric Power Products, Inc.)",
		"A(B), C(D)",
		"(((",
		")))",
		",,,",
		"",
		"\x00(\xff)",
		"A(B (C), Inc.)",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := delimited.ParseSpeakers(s)
		for _, sp := range got {
			// A parsed speaker must always carry something; an entry that is
			// entirely empty should have been dropped.
			if sp.Name == "" && sp.Company == "" {
				t.Fatalf("ParseSpeakers(%q) returned an entirely empty speaker", s)
			}
		}
	})
}
