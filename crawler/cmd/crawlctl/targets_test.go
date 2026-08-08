package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/all"
	"github.com/matt/energy-crawler/internal/sources/conferences"
	"github.com/matt/energy-crawler/internal/sources/ercot"
	"github.com/matt/energy-crawler/internal/sources/tceq"
)

// realRegistry builds the production registry, which is what the exclusion
// rules are actually written against.
func realRegistry(t *testing.T) core.Registry {
	t.Helper()
	reg, err := all.New(all.Config{})
	if err != nil {
		t.Fatalf("build registry: %v", err)
	}
	return reg
}

func TestSelectSources_restrictedSourcesAreExcludedByDefault(t *testing.T) {
	t.Parallel()

	sel, err := selectSources(realRegistry(t), sourceSelection{})
	if err != nil {
		t.Fatalf("selectSources: %v", err)
	}

	// The sources with no compliant acquisition path at all. Written out so
	// that adding one is a deliberate edit here rather than a silent shrink of
	// what a default run covers.
	wantSkipped := []string{conferences.DCWName, tceq.NSRName}
	for _, name := range wantSkipped {
		if slices.Contains(sel.Names(), name) {
			t.Errorf("%s is included in a default run; it is robots-restricted with no compliant path", name)
		}
	}
	var skipped []string
	for _, s := range sel.Skipped {
		skipped = append(skipped, s.Name)
		if s.Reason == "" {
			t.Errorf("%s was skipped with no reason; a silent skip is indistinguishable from a "+
				"source that had no new work", s.Name)
		}
	}
	slices.Sort(skipped)
	if !slices.Equal(skipped, wantSkipped) {
		t.Errorf("Skipped = %v, want exactly %v", skipped, wantSkipped)
	}
	// ERCOT is restricted but its default ingest is the local drop directory,
	// which contacts no ERCOT host. Excluding it would disable a compliant path.
	if !slices.Contains(sel.Names(), ercot.Source) {
		t.Errorf("%s is excluded from a default run; its drop-directory ingest is compliant "+
			"and must work normally", ercot.Source)
	}
}

func TestSelectSources_restrictedNeedsBothTheFlagAndTheName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		sel          sourceSelection
		wantIncluded bool
		reasonHas    string
	}{
		{
			name:      "neither",
			sel:       sourceSelection{},
			reasonHas: "--include-restricted --source=" + tceq.NSRName,
		},
		{
			name:      "named without the flag",
			sel:       sourceSelection{Source: tceq.NSRName},
			reasonHas: "pass --include-restricted",
		},
		{
			name:      "flag without the name",
			sel:       sourceSelection{IncludeRestricted: true},
			reasonHas: "--include-restricted alone is not enough",
		},
		{
			name:         "both",
			sel:          sourceSelection{Source: tceq.NSRName, IncludeRestricted: true},
			wantIncluded: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sel, err := selectSources(realRegistry(t), tt.sel)
			if err != nil {
				t.Fatalf("selectSources: %v", err)
			}
			included := slices.Contains(sel.Names(), tceq.NSRName)
			if included != tt.wantIncluded {
				t.Fatalf("%s included = %v, want %v", tceq.NSRName, included, tt.wantIncluded)
			}
			if tt.wantIncluded {
				return
			}
			var reason string
			for _, s := range sel.Skipped {
				if s.Name == tceq.NSRName {
					reason = s.Reason
				}
			}
			if reason == "" {
				t.Fatalf("%s was excluded with no reason recorded; a silent skip is the failure "+
					"mode this rule exists to prevent", tceq.NSRName)
			}
			if !strings.Contains(reason, tt.reasonHas) {
				t.Errorf("reason = %q, want it to mention %q", reason, tt.reasonHas)
			}
		})
	}
}

// The skip must reach the operator, not just the report struct.
func TestReportSkips_writesEverySkipToTheStream(t *testing.T) {
	t.Parallel()

	sel, err := selectSources(realRegistry(t), sourceSelection{})
	if err != nil {
		t.Fatalf("selectSources: %v", err)
	}
	var buf bytes.Buffer
	reportSkips(&buf, sel.Skipped)

	out := buf.String()
	if !strings.Contains(out, tceq.NSRName) {
		t.Errorf("skip output %q does not name %s", out, tceq.NSRName)
	}
	if !strings.Contains(out, "skipping source") {
		t.Errorf("skip output %q does not say a source was skipped", out)
	}
}

// Deliberately including a restricted source has to be visible in the run's own
// output, not only in the shell history.
func TestReportIncludedRestricted_warnsWhenOneIsPulledIn(t *testing.T) {
	t.Parallel()

	sel, err := selectSources(realRegistry(t), sourceSelection{
		Source: tceq.NSRName, IncludeRestricted: true,
	})
	if err != nil {
		t.Fatalf("selectSources: %v", err)
	}
	var buf bytes.Buffer
	reportIncludedRestricted(&buf, sel)

	out := buf.String()
	if !strings.Contains(out, "robots-restricted") || !strings.Contains(out, tceq.NSRName) {
		t.Errorf("output %q does not warn that %s was included", out, tceq.NSRName)
	}
}

// A default run must not warn about ERCOT: it is included on its compliant
// path, and a warning there would train operators to ignore the real one.
func TestReportIncludedRestricted_silentForERCOTOnItsCompliantPath(t *testing.T) {
	t.Parallel()

	sel, err := selectSources(realRegistry(t), sourceSelection{})
	if err != nil {
		t.Fatalf("selectSources: %v", err)
	}
	var buf bytes.Buffer
	reportIncludedRestricted(&buf, sel)
	if buf.Len() != 0 {
		t.Errorf("default run warned about a restricted source: %q", buf.String())
	}
}

func TestSelectSources_unknownSourceIsAUsageError(t *testing.T) {
	t.Parallel()

	_, err := selectSources(realRegistry(t), sourceSelection{Source: "nope"})
	if err == nil {
		t.Fatal("selectSources with an unknown source = nil, want an error")
	}
	if !strings.Contains(err.Error(), "unknown source") {
		t.Errorf("error = %q, want it to say the source is unknown", err)
	}
	// The message must list what is available, or the operator has to go
	// looking for a spelling.
	if !strings.Contains(err.Error(), ercot.Source) {
		t.Errorf("error = %q, want it to list the registered sources", err)
	}
}

func TestSelectSources_namedSourceNarrowsToJustThatSource(t *testing.T) {
	t.Parallel()

	sel, err := selectSources(realRegistry(t), sourceSelection{Source: ercot.Source})
	if err != nil {
		t.Fatalf("selectSources: %v", err)
	}
	if got := sel.Names(); !slices.Equal(got, []string{ercot.Source}) {
		t.Errorf("Names() = %q, want only %q", got, ercot.Source)
	}
	if !sel.Allows(ercot.Source) || sel.Allows("puct.daily") {
		t.Error("Allows does not match the narrowed selection")
	}
}
