package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/all"
)

// sourceSelection is the pair of flags that decide which sources a `seed` or
// `run` covers.
type sourceSelection struct {
	// Source restricts the command to one registry name. Empty means every
	// source that a default run includes.
	Source string
	// IncludeRestricted lifts the exclusion of robots-restricted sources. On
	// its own it does nothing: a restricted source must also be named with
	// Source, so including one is always two deliberate acts rather than a
	// blanket switch that could be left on in a script.
	IncludeRestricted bool
}

// skippedSource records a source that was left out, and why. The reason is
// printed rather than swallowed: a silent skip looks exactly like a source that
// had no work, and telling those two apart after the fact is impossible.
type skippedSource struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// selection is the outcome of resolving sourceSelection against a registry.
type selection struct {
	// Request is the flags this selection was resolved from, kept so that a
	// message about a job the run declined can name the flag responsible.
	Request sourceSelection
	// Included are the descriptors the command will act on, in registry order.
	Included []all.Descriptor
	// Skipped are the sources deliberately left out.
	Skipped []skippedSource
}

// Names returns the included source names.
func (s selection) Names() []string {
	out := make([]string, len(s.Included))
	for i, d := range s.Included {
		out[i] = d.Name
	}
	return out
}

// Allows reports whether name is one of the included sources.
func (s selection) Allows(name string) bool {
	for _, d := range s.Included {
		if d.Name == name {
			return true
		}
	}
	return false
}

// selectSources resolves which registered sources a command covers.
//
// The rule for a robots-restricted source is the one docs/ARCHITECTURE.md asks
// for and NOTES-tx.md insists on: excluded from default runs, and included only
// when the operator both passes --include-restricted and names it with
// --source. Naming it without the flag, or passing the flag without naming it,
// leaves it out — with a message saying exactly what the other half is.
func selectSources(reg core.Registry, sel sourceSelection) (selection, error) {
	descs := all.Descriptors(reg)

	if name := strings.TrimSpace(sel.Source); name != "" {
		var found *all.Descriptor
		for i := range descs {
			if descs[i].Name == name {
				found = &descs[i]
				break
			}
		}
		if found == nil {
			return selection{}, usageErrorf("unknown source %q; registered sources are %s",
				name, strings.Join(reg.Names(), ", "))
		}
		descs = []all.Descriptor{*found}
	}

	out := selection{Request: sel}
	for _, d := range descs {
		switch {
		case d.DefaultEnabled:
			out.Included = append(out.Included, d)
		case sel.IncludeRestricted && sel.Source == d.Name:
			out.Included = append(out.Included, d)
		default:
			out.Skipped = append(out.Skipped, skippedSource{Name: d.Name, Reason: skipReason(d, sel)})
		}
	}
	return out, nil
}

// skipReason explains why a source was left out and what would include it.
func skipReason(d all.Descriptor, sel sourceSelection) string {
	const why = "robots-restricted and excluded from default runs"
	switch {
	case sel.Source == d.Name && !sel.IncludeRestricted:
		return fmt.Sprintf("%s; pass --include-restricted as well as --source=%s to include it", why, d.Name)
	case sel.IncludeRestricted && sel.Source == "":
		return fmt.Sprintf("%s; --include-restricted alone is not enough, name it with --source=%s", why, d.Name)
	default:
		return fmt.Sprintf("%s; pass --include-restricted --source=%s to include it", why, d.Name)
	}
}

// reportSkips writes one line per skipped source to w, plus any compliance note
// the source carries. Nothing is skipped quietly.
func reportSkips(w io.Writer, skipped []skippedSource) {
	for _, s := range skipped {
		fmt.Fprintf(w, "crawlctl: skipping source %s: %s\n", s.Name, s.Reason)
	}
}

// reportIncludedRestricted warns when a run deliberately includes a
// robots-restricted source, so the decision appears in the transcript of the
// run and not only in the shell history.
func reportIncludedRestricted(w io.Writer, sel selection) {
	for _, d := range sel.Included {
		if !d.Restricted || d.DefaultEnabled {
			continue
		}
		fmt.Fprintf(w, "crawlctl: warning: including robots-restricted source %s at your explicit request.\n", d.Name)
		if d.Note != "" {
			for _, line := range wrap(d.Note, 76, "  ") {
				fmt.Fprintln(w, line)
			}
		}
	}
}
