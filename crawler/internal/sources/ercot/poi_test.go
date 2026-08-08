package ercot

import (
	"slices"
	"testing"
)

// TestParsePOI_EveryLiveFormat covers each POI Location shape named in
// docs/SOURCES.md plus every other shape observed in the live July 2026 sheet.
// The raw string must always survive, whatever else is or is not extracted.
func TestParsePOI_EveryLiveFormat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		in         string
		wantKV     float64
		wantTap    bool
		wantBuses  []int
		wantSubstr string // expected Substation, "" = do not assert
		wantEnds   []POIEndpoint
	}{
		{
			name:       "bus_prefix_name_voltage",
			in:         "59903 Bearkat 345kV",
			wantKV:     345,
			wantBuses:  []int{59903},
			wantSubstr: "Bearkat",
		},
		{
			name:      "tap_between_two_buses",
			in:        "tap 345kV 3109 Stryker - 3123 Trinidad",
			wantKV:    345,
			wantTap:   true,
			wantBuses: []int{3109, 3123},
			wantEnds: []POIEndpoint{
				{Name: "Stryker", Bus: 3109},
				{Name: "Trinidad", Bus: 3123},
			},
		},
		{
			name:       "hash_prefixed_bus_spaced_unit",
			in:         "#60404 Solstice Substation 345 kV",
			wantKV:     345,
			wantBuses:  []int{60404},
			wantSubstr: "Solstice Substation",
		},
		{
			name:       "prose_voltage_first",
			in:         "To the 138 kV Valley View Substation",
			wantKV:     138,
			wantSubstr: "Valley View Substation",
		},
		{
			name:       "parenthesised_bus_after_name",
			in:         "69 kV Tynan Substation (#8107)",
			wantKV:     69,
			wantBuses:  []int{8107},
			wantSubstr: "Tynan Substation",
		},
		{
			name:      "tap_with_to_separator_and_circuit",
			in:        "Tap 345kV 5915 STP to 44200 Hillje 345kV Ckt 64",
			wantKV:    345,
			wantTap:   true,
			wantBuses: []int{5915, 44200},
		},
		{
			name:      "bracketed_buses_with_alnum_names",
			in:        "Tap EDITHCLA7B [60505] -- TESLA7A [60501] 345kV ckt2",
			wantKV:    345,
			wantTap:   true,
			wantBuses: []int{60505, 60501},
		},
		{
			name:      "psse_decimal_voltages_must_not_become_buses",
			in:        "Tap on 2427 WATMLL_W5 345.00 - 2432 TRICRN1_5 345.00 345kV line ckt 1.",
			wantKV:    345,
			wantTap:   true,
			wantBuses: []int{2427, 2432},
		},
		{
			name:       "labelled_bus_name_and_number_with_newlines",
			in:         "Bus Name: TnMainland1,\nBus Number: 38830,\n\n",
			wantBuses:  []int{38830},
			wantSubstr: "TnMainland1",
		},
		{
			name:       "embedded_newline_then_prose_note",
			in:         "10198 ESKOTA_9 138kV\n\n (PSS/E BUS #10198, Station Name: ESKOTA_8, kV: 138 kV)\nProperty is adjacent (West) to the Oncor Sweetwater Eskota Switch #10198.",
			wantKV:     138,
			wantBuses:  []int{10198},
			wantSubstr: "ESKOTA_9",
		},
		{
			name:       "trailing_newline_only",
			in:         "44040 Bailey 345kV \n",
			wantKV:     345,
			wantBuses:  []int{44040},
			wantSubstr: "Bailey",
		},
		{
			name:       "bus_in_plain_parens",
			in:         "Morrow Lake Switch 138kV (5896)",
			wantKV:     138,
			wantBuses:  []int{5896},
			wantSubstr: "Morrow Lake Switch",
		},
		{
			name:       "bus_hash_in_parens_with_label",
			in:         "Pottsville Switching Substation (Bus# 178)",
			wantBuses:  []int{178},
			wantSubstr: "Pottsville Switching Substation",
		},
		{
			name:      "en_dash_separator",
			in:        "Tap 138kV 3325 Blackburn Switch – 3272 Palestine ",
			wantKV:    138,
			wantTap:   true,
			wantBuses: []int{3325, 3272},
		},
		{
			name:      "uppercase_tap_line_from_to",
			in:        "TAP 345 KV LINE FROM TRADINGHOUSE (#3405) TO TEMPLE PECAN CREEK (#3412) SUBSTATIONS",
			wantKV:    345,
			wantTap:   true,
			wantBuses: []int{3405, 3412},
		},
		{
			name:       "station_code_suffix_stripped",
			in:         "161257 Torrecillas 345kV Station code: TORR",
			wantKV:     345,
			wantBuses:  []int{161257},
			wantSubstr: "Torrecillas",
		},
		{
			name:      "circuit_number_is_not_a_bus",
			in:        "Tap Gulftie (43340) – Pledger (43120) circuit 60",
			wantTap:   true,
			wantBuses: []int{43340, 43120},
		},
		{
			name:   "empty_cell",
			in:     "",
			wantKV: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ParsePOI(tc.in)

			// The raw string must always survive, unmodified.
			if got.Raw != tc.in {
				t.Errorf("Raw = %q, want the input verbatim %q", got.Raw, tc.in)
			}
			if got.KV != tc.wantKV {
				t.Errorf("KV = %v, want %v", got.KV, tc.wantKV)
			}
			if got.IsTap != tc.wantTap {
				t.Errorf("IsTap = %v, want %v", got.IsTap, tc.wantTap)
			}
			if tc.wantBuses != nil && !slices.Equal(got.BusNumbers, tc.wantBuses) {
				t.Errorf("BusNumbers = %v, want %v", got.BusNumbers, tc.wantBuses)
			}
			if tc.wantBuses == nil && len(got.BusNumbers) > 0 && tc.in != "" {
				t.Logf("BusNumbers = %v (not asserted)", got.BusNumbers)
			}
			if tc.wantSubstr != "" && got.Substation != tc.wantSubstr {
				t.Errorf("Substation = %q, want %q", got.Substation, tc.wantSubstr)
			}
			for i, want := range tc.wantEnds {
				if i >= len(got.Endpoints) {
					t.Fatalf("Endpoints has %d entries, want at least %d (%v)", len(got.Endpoints), len(tc.wantEnds), got.Endpoints)
				}
				if got.Endpoints[i] != want {
					t.Errorf("Endpoints[%d] = %+v, want %+v", i, got.Endpoints[i], want)
				}
			}
		})
	}
}

// TestParsePOI_NeverPanicsOnHostileInput asserts the parser's contract that it
// never fails: these cells come from a third-party spreadsheet.
func TestParsePOI_NeverPanicsOnHostileInput(t *testing.T) {
	t.Parallel()
	inputs := []string{
		"", " ", "\n\n\n", "kV", "345kV", "((((", "]]]]", "- - - -",
		"tap", "tap - ", "Tap  --  ", "#", "###", "Bus Name:", "Bus Number:",
		"999999999999999999999999 kV", "\x00\x01", "0.0.0.0", "to the",
	}
	for _, in := range inputs {
		got := ParsePOI(in)
		if got.Raw != in {
			t.Errorf("ParsePOI(%q).Raw = %q, want the input verbatim", in, got.Raw)
		}
	}
}

// TestParsePOI_MultilineKeepsNotes asserts the trailing prose is retained
// rather than discarded or welded onto the substation name.
func TestParsePOI_MultilineKeepsNotes(t *testing.T) {
	t.Parallel()
	in := "Tap 345kV 6101 Riley - 1422 Bowman\nByrd Road Switch"
	got := ParsePOI(in)
	if got.Notes != "Byrd Road Switch" {
		t.Errorf("Notes = %q, want %q", got.Notes, "Byrd Road Switch")
	}
	if !got.IsTap {
		t.Error("IsTap = false, want true")
	}
	if !slices.Equal(got.BusNumbers, []int{6101, 1422}) {
		t.Errorf("BusNumbers = %v, want [6101 1422]", got.BusNumbers)
	}
}

func FuzzParsePOI(f *testing.F) {
	for _, s := range []string{
		"59903 Bearkat 345kV",
		"tap 345kV 3109 Stryker - 3123 Trinidad",
		"#60404 Solstice Substation 345 kV",
		"To the 138 kV Valley View Substation",
		"Bus Name: X,\nBus Number: 1,\n\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := ParsePOI(s)
		if got.Raw != s {
			t.Fatalf("Raw = %q, want %q", got.Raw, s)
		}
		if got.KV < 0 {
			t.Fatalf("negative KV %v from %q", got.KV, s)
		}
		for _, b := range got.BusNumbers {
			if b < 10 {
				t.Fatalf("implausible bus number %d from %q", b, s)
			}
		}
	})
}
