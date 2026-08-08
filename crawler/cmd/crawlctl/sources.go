package main

import (
	"context"
	"fmt"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/all"
)

// sourceReport is the --json shape of one row of `crawlctl sources`.
type sourceReport struct {
	all.Descriptor
	// Seeds is how many seed jobs this source contributes to `crawlctl seed`.
	Seeds int `json:"seeds"`
}

// runSources implements `crawlctl sources`.
//
// It needs no backend: the registry is built from configuration alone, so
// listing sources works before any directory exists and against a machine with
// no AWS credentials.
func runSources(_ context.Context, a *app, args []string) error {
	fs := a.newFlagSet("sources")
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: crawlctl sources [flags]\n\n"+
			"List every registered crawler with its robots posture and whether a default\n"+
			"run includes it.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageErrorf("sources takes no positional arguments, got %q", fs.Args())
	}
	if err := a.global.validate(); err != nil {
		return err
	}

	reg, err := a.registry()
	if err != nil {
		return err
	}

	descs := all.Descriptors(reg)
	reports := make([]sourceReport, 0, len(descs))
	for _, d := range descs {
		c, ok := reg.Get(d.Name)
		if !ok {
			continue
		}
		reports = append(reports, sourceReport{Descriptor: d, Seeds: len(c.Seeds())})
	}

	if a.global.JSON {
		return a.emitJSON(struct {
			Sources []sourceReport `json:"sources"`
		}{reports})
	}

	rows := make([][]string, 0, len(reports))
	for _, r := range reports {
		rows = append(rows, []string{r.Name, robotsLabel(r.Restricted), enablementLabel(r.DefaultEnabled), fmt.Sprint(r.Seeds)})
	}
	if err := table(a.stdout, []string{"SOURCE", "ROBOTS", "DEFAULT RUN", "SEEDS"}, rows); err != nil {
		return err
	}

	// The notes are the part an operator actually has to read, so they are
	// printed rather than truncated into a column.
	first := true
	for _, r := range reports {
		if r.Note == "" {
			continue
		}
		if first {
			fmt.Fprintln(a.stdout, "\nNotes:")
			first = false
		}
		fmt.Fprintf(a.stdout, "  %s\n", r.Name)
		for _, line := range wrap(r.Note, 76, "    ") {
			fmt.Fprintln(a.stdout, line)
		}
	}
	return nil
}

// robotsLabel renders the publisher's posture.
func robotsLabel(restricted bool) string {
	if restricted {
		return "restricted"
	}
	return "allowed"
}

// enablementLabel renders whether a default run includes the source.
func enablementLabel(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "excluded"
}

// registry builds the shared source registry for this invocation.
//
// It is the same function cmd/lambda-worker calls, which is the point: a source
// the CLI can see is a source the deployed worker can run, and the two can
// never drift apart.
func (a *app) registry() (core.Registry, error) {
	reg, err := all.New(a.registryConfig())
	if err != nil {
		return nil, err
	}
	return reg, nil
}
