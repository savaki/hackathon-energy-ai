package conferences

import (
	"context"
	"fmt"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// datasetWriter fans records out to one [records.BatchWriter] per dataset.
//
// Every crawler here writes into three datasets from one artifact, and every
// one of those writers needs its own Discriminator. Centralising the
// construction is the point: a call site that builds a BatchWriter by hand is a
// call site that can forget the field, and forgetting it means two parse jobs
// sharing a (source, dataset, dt=) partition silently overwrite each other.
// Every event in a Gastech run and every page in a Clarion run lands in the
// same partition, so that is the normal case here, not an edge case.
type datasetWriter struct {
	store records.ObjectPutter
	part  time.Time
	// disc is records.DiscriminatorFromKey(artifactKey), computed once and
	// shared by every dataset's writer. Deriving it from the artifact key —
	// never from a counter, a UUID or the clock — is what keeps a replay an
	// overwrite of the same part rather than an orphaned duplicate.
	disc   string
	meta   map[string]string
	writer map[string]*records.BatchWriter
	// order preserves dataset creation order so keys() is deterministic; a map
	// iteration would reorder core.Result.RecordKeys between runs.
	order []string
}

// newTripleWriter returns a writer for the three datasets this package emits.
//
// artifactKey must be non-empty; [records.DiscriminatorFromKey] of it is what
// separates the writers that would otherwise collide, and it is stable across
// replays because a parse job is defined by the artifact it reads.
func newTripleWriter(store core.ObjectStore, partition time.Time, artifactKey string, meta map[string]string) (*datasetWriter, error) {
	if store == nil {
		return nil, fmt.Errorf("conferences: nil object store")
	}
	if artifactKey == "" {
		return nil, ErrNoArtifactKey
	}
	if partition.IsZero() {
		return nil, fmt.Errorf("conferences: record partition is required (pass the artifact's fetch time, not the clock)")
	}
	return &datasetWriter{
		store:  store,
		part:   partition,
		disc:   records.DiscriminatorFromKey(artifactKey),
		meta:   meta,
		writer: map[string]*records.BatchWriter{},
	}, nil
}

// writerFor returns the writer for a dataset, creating it on first use so a run that
// emits no speakers does not leave an empty speaker partition behind.
func (d *datasetWriter) writerFor(dataset string) (*records.BatchWriter, error) {
	if w, ok := d.writer[dataset]; ok {
		return w, nil
	}
	w, err := records.NewBatchWriter(d.store, records.BatchConfig{
		Source:    Source,
		Dataset:   dataset,
		Partition: d.part,
		// Required. See the type comment: without it, two events parsed into
		// one partition both emit part-0000 and the second destroys the first.
		Discriminator: d.disc,
		Meta:          d.meta,
	})
	if err != nil {
		return nil, fmt.Errorf("conferences: %s: %w", dataset, err)
	}
	d.writer[dataset] = w
	d.order = append(d.order, dataset)
	return w, nil
}

// write builds an envelope and appends it to the dataset's part.
func (d *datasetWriter) write(ctx context.Context, dataset string, b records.Builder, naturalKey []string, observedAt time.Time, payload any) error {
	w, err := d.writerFor(dataset)
	if err != nil {
		return err
	}
	b.Dataset = dataset
	env, err := b.Envelope(naturalKey, observedAt, payload)
	if err != nil {
		return fmt.Errorf("conferences: %s: %v: %w", dataset, naturalKey, err)
	}
	if err := w.Write(ctx, env); err != nil {
		return fmt.Errorf("conferences: %s: %v: %w", dataset, naturalKey, err)
	}
	return nil
}

// close flushes every dataset. It is idempotent, so the deferred call alongside
// an explicit one on the success path is safe.
func (d *datasetWriter) close(ctx context.Context) error {
	for _, name := range d.order {
		if err := d.writer[name].Close(ctx); err != nil {
			return fmt.Errorf("conferences: %s: close: %w", name, err)
		}
	}
	return nil
}

// keys returns every part key written, in dataset creation order.
func (d *datasetWriter) keys() []string {
	var out []string
	for _, name := range d.order {
		out = append(out, d.writer[name].Keys()...)
	}
	return out
}

// count returns the total number of envelopes accepted across all datasets.
func (d *datasetWriter) count() int {
	n := 0
	for _, name := range d.order {
		n += d.writer[name].Count()
	}
	return n
}
