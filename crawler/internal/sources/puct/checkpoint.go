package puct

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// CheckpointLayout is the date format used inside a stored [Checkpoint]. It is
// deliberately not the wire format the Interchange uses: a checkpoint is our
// state, and an ISO date sorts and compares correctly.
const CheckpointLayout = "2006-01-02"

// Checkpoint is the cursor a daily run resumes from. It is stored as opaque
// JSON through [core.StateStore], which never parses it.
type Checkpoint struct {
	// LastFilingDate is the most recent filing date already captured, as
	// YYYY-MM-DD. The next run re-queries from this date inclusive rather than
	// the day after: the Interchange accepts same-day late filings, so an
	// exclusive cursor silently drops them. Records are keyed on control and
	// item number, so re-reading a day is an upsert, not a duplicate.
	LastFilingDate string `json:"last_filing_date,omitempty"`
	// LastRun is when the checkpoint was last advanced, for operator
	// diagnostics only. Nothing keys off it.
	LastRun time.Time `json:"last_run,omitempty"`
}

// Date returns LastFilingDate parsed, and false when it is unset or malformed.
func (c Checkpoint) Date() (time.Time, bool) {
	if c.LastFilingDate == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(CheckpointLayout, c.LastFilingDate)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// LoadCheckpoint reads the cursor for a source. A missing, empty or unparseable
// checkpoint returns the zero Checkpoint with a nil error: "no cursor" and
// "corrupt cursor" both mean the same thing operationally — fall back to the
// configured lookback — and failing the run instead would wedge the source
// until someone hand-edited the state store.
func LoadCheckpoint(ctx context.Context, state core.StateStore, source string) (Checkpoint, error) {
	if state == nil {
		return Checkpoint{}, nil
	}
	raw, err := state.GetCheckpoint(ctx, source)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("puct: reading checkpoint for %s: %w", source, err)
	}
	if len(raw) == 0 {
		return Checkpoint{}, nil
	}
	var c Checkpoint
	if err := json.Unmarshal(raw, &c); err != nil {
		return Checkpoint{}, nil
	}
	return c, nil
}

// SaveCheckpoint writes the cursor for a source.
//
// Callers must only call this after the records for the covered range have been
// written successfully. Advancing on a failed parse would skip the day
// permanently, which is the one failure mode a checkpoint must never have.
func SaveCheckpoint(ctx context.Context, state core.StateStore, source string, c Checkpoint) error {
	if state == nil {
		return nil
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("puct: encoding checkpoint for %s: %w", source, err)
	}
	if err := state.PutCheckpoint(ctx, source, raw); err != nil {
		return fmt.Errorf("puct: writing checkpoint for %s: %w", source, err)
	}
	return nil
}
