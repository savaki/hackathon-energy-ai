package sec

import (
	"encoding/json"
	"fmt"
	"time"
)

// Checkpoint is the per-query incremental cursor: the maximum file_date seen
// for one catalog query.
//
// It is file_date based on purpose. EDGAR indexes a filing under the date it
// was filed, the search API filters on exactly that field
// (dateRange=custom&startdt&enddt), and a checkpoint that filters on the same
// field it advances over cannot drift. Ad-hoc queries never write one; see
// [IsAdHoc].
type Checkpoint struct {
	// Query is the catalog query this cursor belongs to.
	Query string `json:"query"`
	// LastFileDate is the maximum file_date seen, date precision, UTC.
	LastFileDate time.Time `json:"last_file_date,omitempty"`
	// HitsSeen is the hit count of the last parsed pull, for run manifests.
	HitsSeen int `json:"hits_seen,omitempty"`
	// UpdatedAt is when this crawler last advanced the cursor. Our clock,
	// never the source's, and deliberately not used for filtering.
	UpdatedAt time.Time `json:"checkpoint_written_at,omitempty"`
}

// Advanced returns the cursor moved forward by one parsed pull.
//
// It never moves backwards: a replay of an old artifact, or a window that
// happened to contain nothing new, must not rewind the cursor and cause the
// next discovery to re-crawl from an earlier date. Monotonicity is what makes
// a re-run safe.
func (cp Checkpoint) Advanced(maxFileDate time.Time, hits int, now time.Time) Checkpoint {
	next := cp
	if maxFileDate.After(next.LastFileDate) {
		next.LastFileDate = maxFileDate.UTC()
	}
	next.HitsSeen = hits
	next.UpdatedAt = now.UTC()
	return next
}

// CheckpointState is the whole persisted cursor set, one entry per catalog
// query, stored as opaque JSON through core.StateStore.
type CheckpointState struct {
	Version int                   `json:"version"`
	Queries map[string]Checkpoint `json:"queries"`
}

// LoadCheckpointState decodes persisted state. Absent or empty state is not an
// error: it is a first run, and returns an initialised, empty state.
func LoadCheckpointState(b []byte) (*CheckpointState, error) {
	s := &CheckpointState{Version: 1, Queries: map[string]Checkpoint{}}
	if len(b) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("sec: decoding checkpoint state: %w", err)
	}
	if s.Queries == nil {
		s.Queries = map[string]Checkpoint{}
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
		return nil, fmt.Errorf("sec: encoding checkpoint state: %w", err)
	}
	return b, nil
}

// Get returns the cursor for a query, or a zero cursor on a first run.
func (s *CheckpointState) Get(query string) Checkpoint {
	if cp, ok := s.Queries[query]; ok {
		return cp
	}
	return Checkpoint{Query: query}
}

// Set stores a cursor.
func (s *CheckpointState) Set(cp Checkpoint) {
	if s.Queries == nil {
		s.Queries = map[string]Checkpoint{}
	}
	s.Queries[cp.Query] = cp
}
