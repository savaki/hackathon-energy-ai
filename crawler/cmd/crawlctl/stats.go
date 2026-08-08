package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// recordsPrefix is the top-level object-store prefix emitted records live
// under, per docs/ARCHITECTURE.md.
const recordsPrefix = records.DefaultPrefix + "/"

// queueStats is the queue half of `crawlctl stats`.
type queueStats struct {
	// Available reports whether these numbers could be read at all. On the AWS
	// backend they cannot: queue depth is a CloudWatch metric and the
	// dead-letter queue is a separate SQS queue, neither of which core.Queue
	// exposes. Reporting zeros there would be a lie shaped like data.
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`

	Pending int `json:"pending"`
	Leased  int `json:"leased"`
	Dead    int `json:"dead"`
	// DeadBySource counts dead-lettered jobs per source, so a systematically
	// broken source is visible without opening the spool.
	DeadBySource map[string]int `json:"dead_by_source,omitempty"`
}

// datasetStats counts one source/dataset pair's emitted records.
type datasetStats struct {
	Source  string `json:"source"`
	Dataset string `json:"dataset"`
	Parts   int    `json:"parts"`
	Records int    `json:"records"`
}

// statsReport is the --json shape of `crawlctl stats`.
type statsReport struct {
	Queue queueStats `json:"queue"`
	// Datasets is one row per source/dataset, sorted for stable output.
	Datasets []datasetStats `json:"datasets"`
	// RecordsBySource is the per-source total the CLI contract asks for.
	RecordsBySource map[string]int `json:"records_by_source"`
	// Artifacts counts raw captured objects.
	Artifacts int `json:"artifacts"`
}

// runStats implements `crawlctl stats`.
func runStats(ctx context.Context, a *app, args []string) error {
	fs := a.newFlagSet("stats")
	countRecords := fs.Bool("count-records", true,
		"decode every record part to count envelopes; false counts parts only, which is much faster on a large store")
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: crawlctl stats [flags]\n\n"+
			"Report queue depth, dead-letter count and records emitted per source.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageErrorf("stats takes no positional arguments, got %q", fs.Args())
	}

	b, err := a.openBackend(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = b.Close() }()

	report := statsReport{Queue: collectQueueStats(ctx, b)}
	if err := collectRecordStats(ctx, b.Store, &report, *countRecords); err != nil {
		return err
	}

	if a.global.JSON {
		return a.emitJSON(report)
	}
	return writeStats(a.stdout, report, *countRecords)
}

// collectQueueStats reads the queue's occupancy, which only the local spool can
// answer.
func collectQueueStats(ctx context.Context, b *backend) queueStats {
	if b.LocalQueue == nil {
		return queueStats{
			Available: false,
			Reason: "queue depth and dead letters are not readable through core.Queue on the aws " +
				"backend; use the CloudWatch ApproximateNumberOfMessages metric and the redrive queue",
		}
	}
	s := b.LocalQueue.Stats()
	out := queueStats{Available: true, Pending: s.Pending, Leased: s.Leased, Dead: s.Dead}

	dead, err := b.LocalQueue.DeadJobs(ctx)
	if err != nil {
		out.Reason = fmt.Sprintf("dead-letter spool could not be read: %v", err)
		return out
	}
	if len(dead) > 0 {
		out.DeadBySource = make(map[string]int, len(dead))
		for _, d := range dead {
			out.DeadBySource[d.Job.Source]++
		}
	}
	return out
}

// collectRecordStats walks records/ and raw/ and counts what is there.
func collectRecordStats(ctx context.Context, store core.ObjectStore, report *statsReport, decode bool) error {
	keys, err := store.List(ctx, recordsPrefix)
	if err != nil {
		return fmt.Errorf("list %q: %w", recordsPrefix, err)
	}

	type key struct{ source, dataset string }
	agg := make(map[key]*datasetStats)
	for _, k := range keys {
		source, dataset, ok := splitRecordKey(k)
		if !ok {
			continue
		}
		id := key{source, dataset}
		st, seen := agg[id]
		if !seen {
			st = &datasetStats{Source: source, Dataset: dataset}
			agg[id] = st
		}
		st.Parts++
		if !decode {
			continue
		}
		n, err := countEnvelopes(ctx, store, k)
		if err != nil {
			return err
		}
		st.Records += n
	}

	report.Datasets = make([]datasetStats, 0, len(agg))
	report.RecordsBySource = make(map[string]int, len(agg))
	for _, st := range agg {
		report.Datasets = append(report.Datasets, *st)
		report.RecordsBySource[st.Source] += st.Records
	}
	sort.Slice(report.Datasets, func(i, j int) bool {
		if report.Datasets[i].Source != report.Datasets[j].Source {
			return report.Datasets[i].Source < report.Datasets[j].Source
		}
		return report.Datasets[i].Dataset < report.Datasets[j].Dataset
	})

	raw, err := store.List(ctx, "raw/")
	if err != nil {
		return fmt.Errorf("list %q: %w", "raw/", err)
	}
	report.Artifacts = len(raw)
	return nil
}

// countEnvelopes decodes one record part and returns how many envelopes it
// holds.
func countEnvelopes(ctx context.Context, store core.ObjectStore, key string) (int, error) {
	rc, err := store.Get(ctx, key)
	if err != nil {
		return 0, fmt.Errorf("read %q: %w", key, err)
	}
	body, readErr := io.ReadAll(rc)
	closeErr := rc.Close()
	if readErr != nil {
		return 0, fmt.Errorf("read %q: %w", key, readErr)
	}
	if closeErr != nil {
		return 0, fmt.Errorf("close %q: %w", key, closeErr)
	}
	envs, err := records.ReadBatch(bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("decode %q: %w", key, err)
	}
	return len(envs), nil
}

// splitRecordKey pulls the source and dataset out of a record key laid out as
// records/{source}/{dataset}/dt={date}/part-{disc}-{nnnn}.jsonl.gz.
//
// Only the four path elements matter here, so the optional {disc} — see
// records.BatchConfig.Discriminator — needs no handling: it lives inside the
// filename, which this function never parses.
//
// Anything that does not match that shape is reported as not a record part
// rather than guessed at: mis-attributing an object to a source would corrupt
// the only number this command exists to produce.
func splitRecordKey(key string) (source, dataset string, ok bool) {
	if !strings.HasPrefix(key, recordsPrefix) || !strings.HasSuffix(key, recordPartSuffix) {
		return "", "", false
	}
	parts := strings.Split(strings.TrimPrefix(key, recordsPrefix), "/")
	if len(parts) != 4 {
		return "", "", false
	}
	if parts[0] == "" || parts[1] == "" || !strings.HasPrefix(parts[2], "dt=") {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// writeStats renders the human-readable report.
func writeStats(w io.Writer, r statsReport, decoded bool) error {
	fmt.Fprintln(w, "queue")
	if r.Queue.Available {
		fmt.Fprintf(w, "  pending %d · leased %d · dead-lettered %d\n", r.Queue.Pending, r.Queue.Leased, r.Queue.Dead)
		names := make([]string, 0, len(r.Queue.DeadBySource))
		for n := range r.Queue.DeadBySource {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Fprintf(w, "    dead: %s × %d\n", n, r.Queue.DeadBySource[n])
		}
	} else {
		fmt.Fprintf(w, "  unavailable: %s\n", r.Queue.Reason)
	}
	if r.Queue.Available && r.Queue.Reason != "" {
		fmt.Fprintf(w, "  note: %s\n", r.Queue.Reason)
	}

	fmt.Fprintf(w, "\nartifacts under raw/: %d\n\nrecords\n", r.Artifacts)
	if len(r.Datasets) == 0 {
		fmt.Fprintln(w, "  none emitted yet")
		return nil
	}

	rows := make([][]string, 0, len(r.Datasets))
	for _, d := range r.Datasets {
		count := fmt.Sprint(d.Records)
		if !decoded {
			count = "(not counted)"
		}
		rows = append(rows, []string{d.Source, d.Dataset, fmt.Sprint(d.Parts), count})
	}
	if err := table(w, []string{"SOURCE", "DATASET", "PARTS", "RECORDS"}, rows); err != nil {
		return err
	}

	if !decoded {
		fmt.Fprintln(w, "\n(record counts skipped: --count-records=false)")
		return nil
	}
	fmt.Fprintln(w, "\ntotal records per source")
	names := make([]string, 0, len(r.RecordsBySource))
	for n := range r.RecordsBySource {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(w, "  %-16s %d\n", n, r.RecordsBySource[n])
	}
	return nil
}
