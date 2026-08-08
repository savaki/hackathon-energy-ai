package municipal

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Checkpoint is the per-dataset incremental cursor.
//
// LastApplied is stored as the source's own SoQL floating-timestamp literal
// ("2026-08-03T00:00:00.000") rather than a time.Time. That is deliberate:
// the value round-trips into the next sweep's $where clause byte-for-byte, so
// no timezone interpretation can shift the cursor, and the fixed-width ISO
// layout makes lexical comparison chronological comparison.
type Checkpoint struct {
	// Dataset is the catalog key this cursor belongs to ("{host}/{4x4}").
	Dataset string `json:"dataset"`
	// LastApplied is the maximum application-date literal seen, verbatim from
	// the source. Sweeps query applieddate >= LastApplied — inclusive, so
	// same-day rows filed after the last sweep are re-fetched and upsert.
	LastApplied string `json:"last_applied,omitempty"`
	// RowsSeen is the row count of the most recent parse, for run manifests.
	RowsSeen int `json:"rows_seen,omitempty"`
	// UpdatedAt is when this crawler last advanced the cursor. It is our
	// clock, never the source's, and is never used for filtering.
	UpdatedAt time.Time `json:"checkpoint_written_at,omitempty"`
}

// Advance returns the cursor moved forward to candidate if candidate is later.
//
// It never moves backwards: a partial page, or pages parsed out of order,
// must not rewind the cursor and re-open a window the crawl already covered.
// Monotonicity is the property that makes replaying any parse job safe.
func (cp Checkpoint) Advance(candidate string, rows int, now time.Time) Checkpoint {
	out := cp
	out.RowsSeen = rows
	out.UpdatedAt = now.UTC()
	if CompareApplied(candidate, cp.LastApplied) > 0 {
		out.LastApplied = candidate
	}
	return out
}

// CompareApplied orders two SoQL floating-timestamp literals. The layout is
// fixed-width ISO 8601, so string comparison is chronological; an empty value
// sorts first, which is what makes a first run start from the backfill date.
func CompareApplied(a, b string) int {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	switch {
	case a == b:
		return 0
	case a == "":
		return -1
	case b == "":
		return 1
	}
	return strings.Compare(a, b)
}

// CheckpointState is the whole persisted cursor set, one entry per catalog
// dataset, stored as opaque JSON through core.StateStore under [SocrataName].
type CheckpointState struct {
	Version  int                   `json:"version"`
	Datasets map[string]Checkpoint `json:"datasets"`
}

// LoadCheckpointState decodes persisted state. Absent or empty state is not an
// error — it is a first run — and returns an initialised, empty state.
func LoadCheckpointState(b []byte) (*CheckpointState, error) {
	s := &CheckpointState{Version: 1, Datasets: map[string]Checkpoint{}}
	if len(b) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("municipal: decoding checkpoint state: %w", err)
	}
	if s.Datasets == nil {
		s.Datasets = map[string]Checkpoint{}
	}
	if s.Version == 0 {
		s.Version = 1
	}
	return s, nil
}

// Encode serialises the state for core.StateStore.PutCheckpoint.
func (s *CheckpointState) Encode() ([]byte, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("municipal: encoding checkpoint state: %w", err)
	}
	return b, nil
}

// Get returns the cursor for a dataset, or a zero cursor on a first run.
func (s *CheckpointState) Get(dataset string) Checkpoint {
	if cp, ok := s.Datasets[dataset]; ok {
		return cp
	}
	return Checkpoint{Dataset: dataset}
}

// Set stores a cursor.
func (s *CheckpointState) Set(cp Checkpoint) {
	if s.Datasets == nil {
		s.Datasets = map[string]Checkpoint{}
	}
	s.Datasets[cp.Dataset] = cp
}
