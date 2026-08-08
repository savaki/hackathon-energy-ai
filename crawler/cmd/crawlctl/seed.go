package main

import (
	"context"
	"fmt"

	"github.com/matt/energy-crawler/internal/core"
)

// seedReport is the result of a seed run, and the --json output shape.
type seedReport struct {
	// Sources are the source names that contributed seeds.
	Sources []string `json:"sources"`
	// Jobs is how many seed jobs were enqueued (zero when --dry-run).
	Jobs int `json:"jobs"`
	// Skipped lists sources deliberately left out and why.
	Skipped []skippedSource `json:"skipped,omitempty"`
	// DryRun reports whether anything was actually enqueued.
	DryRun bool `json:"dry_run"`
	// JobIDs are the enqueued job identities, for correlating with `run`.
	JobIDs []string `json:"job_ids,omitempty"`
}

// runSeed implements `crawlctl seed`.
func runSeed(ctx context.Context, a *app, args []string) error {
	fs := a.newFlagSet("seed")
	var (
		source     = fs.String("source", "", "seed only this source (default: every source a default run includes)")
		restricted = fs.Bool("include-restricted", false, "allow a robots-restricted source, which must also be named with --source")
		dryRun     = fs.Bool("dry-run", false, "list the seed jobs without enqueueing them")
	)
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: crawlctl seed [flags]\n\n"+
			"Enqueue each selected source's seed jobs, the local equivalent of the\n"+
			"EventBridge schedules that start a crawl in AWS.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageErrorf("seed takes no positional arguments, got %q", fs.Args())
	}

	// Validated even for --dry-run: a dry run that ignores a bad --backend
	// would report a plan the real run cannot carry out.
	if err := a.global.validate(); err != nil {
		return err
	}

	reg, err := a.registry()
	if err != nil {
		return err
	}
	sel, err := selectSources(reg, sourceSelection{Source: *source, IncludeRestricted: *restricted})
	if err != nil {
		return err
	}
	reportSkips(a.stderr, sel.Skipped)
	reportIncludedRestricted(a.stderr, sel)

	if len(sel.Included) == 0 {
		// Reaching here means every candidate was excluded. That is a legible
		// outcome, not a success: exiting 0 with an empty queue would be the
		// silent no-op this project keeps rejecting.
		return fmt.Errorf("no sources selected; every candidate was excluded (see the messages above)")
	}

	var jobs []core.Job
	for _, d := range sel.Included {
		c, ok := reg.Get(d.Name)
		if !ok {
			continue
		}
		for _, j := range c.Seeds() {
			// A crawler is free to leave Source unset in its seeds; the queue
			// rejects such a job, and filling it in here is cheaper than
			// making every source remember.
			if j.Source == "" {
				j.Source = d.Name
			}
			jobs = append(jobs, j)
		}
	}

	report := seedReport{Sources: sel.Names(), Skipped: sel.Skipped, DryRun: *dryRun}
	for _, j := range jobs {
		report.JobIDs = append(report.JobIDs, j.ID)
	}

	if !*dryRun {
		b, err := a.openBackend(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = b.Close() }()
		if err := b.Queue.Enqueue(ctx, jobs); err != nil {
			return fmt.Errorf("enqueue %d seed jobs: %w", len(jobs), err)
		}
		report.Jobs = len(jobs)
	}

	if a.global.JSON {
		return a.emitJSON(report)
	}
	verb := "enqueued"
	if *dryRun {
		verb = "would enqueue"
	}
	rows := make([][]string, 0, len(jobs))
	for _, j := range jobs {
		rows = append(rows, []string{j.Source, string(j.Kind), j.ID})
	}
	if err := table(a.stdout, []string{"SOURCE", "KIND", "JOB ID"}, rows); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "\n%s %d seed job(s) across %d source(s)\n", verb, len(jobs), len(sel.Included))
	return nil
}
