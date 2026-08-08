package txcomptroller

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// ForbiddenCheckpointFields are the columns that must never drive an
// incremental crawl.
//
// The Comptroller reloads these tables wholesale on a nightly schedule and
// stamps every row with the reload time. Verified live on 2026-08-05: a
// Chapter 380 agreement whose own `lst_upd_ts` is 2022-01-04T04:33Z carries
// `updatedAt` of 2026-08-05T11:22Z, and so does every other row in the table.
// Checkpointing on it therefore either re-ingests the entire table daily or,
// worse, advances the cursor past rows that never actually changed.
var ForbiddenCheckpointFields = []string{"createdAt", "updatedAt", "created_at", "updated_at"}

// ErrForbiddenCheckpointField is returned when a checkpoint is advanced from a
// database-reload artifact rather than the source's own change column.
var ErrForbiddenCheckpointField = errors.New("txcomptroller: refusing to checkpoint on a database-reload artifact")

// Checkpoint is the per-table incremental cursor.
//
// Two fields, not one: a row whose change time is blank — which happens — would
// be invisible to a time-only cursor, and a purely numeric cursor misses an
// edit to an existing row. Advancing either detects the row.
type Checkpoint struct {
	// Table is the table this cursor belongs to.
	Table TableName `json:"table"`
	// LastChange is the maximum value seen in the table's change column. It is
	// the source's own notion of when the row last changed.
	LastChange time.Time `json:"last_change,omitempty"`
	// ChangeColumn records which column LastChange came from, so a checkpoint
	// written before a schema change is recognisably stale rather than silently
	// misapplied.
	ChangeColumn string `json:"change_column,omitempty"`
	// MaxSequence is the highest agreement or record number seen. It is a
	// string because Comptroller identifiers are zero-padded ("000019813") and
	// parsing them to an integer loses the padding the API expects back.
	MaxSequence string `json:"max_sequence,omitempty"`
	// RowsSeen is the row count of the last full pull, for run manifests.
	RowsSeen int `json:"rows_seen,omitempty"`
	// UpdatedAt is when this crawler last advanced the cursor. It is our clock,
	// never the source's, and is deliberately not used for filtering.
	UpdatedAt time.Time `json:"checkpoint_written_at,omitempty"`
}

// CheckpointState is the whole persisted cursor set, one entry per table.
// It is stored as opaque JSON through core.StateStore.
type CheckpointState struct {
	Version int                      `json:"version"`
	Tables  map[TableName]Checkpoint `json:"tables"`
}

// LoadCheckpointState decodes persisted state. Absent or empty state is not an
// error: it is a first run, and returns an initialised, empty state.
func LoadCheckpointState(b []byte) (*CheckpointState, error) {
	s := &CheckpointState{Version: 1, Tables: map[TableName]Checkpoint{}}
	if len(b) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("txcomptroller: decoding checkpoint state: %w", err)
	}
	if s.Tables == nil {
		s.Tables = map[TableName]Checkpoint{}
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
		return nil, fmt.Errorf("txcomptroller: encoding checkpoint state: %w", err)
	}
	return b, nil
}

// Get returns the cursor for a table, or a zero cursor on a first run.
func (s *CheckpointState) Get(name TableName) Checkpoint {
	if cp, ok := s.Tables[name]; ok {
		return cp
	}
	return Checkpoint{Table: name}
}

// Set stores a cursor.
func (s *CheckpointState) Set(cp Checkpoint) {
	if s.Tables == nil {
		s.Tables = map[TableName]Checkpoint{}
	}
	s.Tables[cp.Table] = cp
}

// IsForbiddenCheckpointField reports whether a column is a database-reload
// artifact. Comparison is case-insensitive because the API and the CSV mirrors
// disagree about case.
func IsForbiddenCheckpointField(column string) bool {
	c := strings.TrimSpace(column)
	for _, f := range ForbiddenCheckpointFields {
		if strings.EqualFold(c, f) {
			return true
		}
	}
	return false
}

// CheckpointBuilder accumulates the maximum change time and sequence number
// across the rows of one pull, then produces the advanced cursor.
//
// It refuses to observe a forbidden column. That refusal is the mechanism, not
// a comment: the only way to advance a cursor in this package is through here,
// so a future edit that reaches for `updatedAt` fails a test rather than
// quietly halving the crawl's recall.
type CheckpointBuilder struct {
	table    Table
	previous Checkpoint

	maxChange   time.Time
	maxSequence string
	rows        int
	newRows     int
	err         error
}

// NewCheckpointBuilder starts a cursor advance for a table.
func NewCheckpointBuilder(t Table, previous Checkpoint) *CheckpointBuilder {
	b := &CheckpointBuilder{table: t, previous: previous}
	if IsForbiddenCheckpointField(t.ChangeColumn) {
		b.err = fmt.Errorf("%w: table %s change column is %q",
			ErrForbiddenCheckpointField, t.Name, t.ChangeColumn)
	}
	return b
}

// Observe records one row, keyed by column name. It returns whether the row is
// new or changed relative to the previous cursor, so a caller can count what an
// incremental run would have skipped without changing what it emits.
//
// Every row is always emitted regardless: the object store is the system of
// record and a re-emitted row upserts by RecordID. The cursor exists to bound
// how much is fetched, not to filter what is written.
func (b *CheckpointBuilder) Observe(row map[string]string) bool {
	if b.err != nil {
		return false
	}
	b.rows++

	changed := false
	if col := b.table.ChangeColumn; col != "" {
		if IsForbiddenCheckpointField(col) {
			b.err = fmt.Errorf("%w: %q", ErrForbiddenCheckpointField, col)
			return false
		}
		if t, ok := b.parseChange(row[col]); ok {
			if t.After(b.maxChange) {
				b.maxChange = t
			}
			if b.previous.LastChange.IsZero() || t.After(b.previous.LastChange) {
				changed = true
			}
		}
	}
	if col := b.table.SequenceColumn; col != "" {
		if seq := field.Norm(row[col]); seq != "" {
			if compareSequence(seq, b.maxSequence) > 0 {
				b.maxSequence = seq
			}
			if compareSequence(seq, b.previous.MaxSequence) > 0 {
				changed = true
			}
		}
	}
	if changed {
		b.newRows++
	}
	return changed
}

// parseChange reads a change-column value using the table's declared layout,
// falling back to the general date parser. The Comptroller writes
// "2022-01-04 04:33:00" in the Chapter 380 CSV, "01/02/2006" in the Chapter 312
// CSVs and RFC3339 with a Z suffix through the API, all for the same concept.
func (b *CheckpointBuilder) parseChange(v string) (time.Time, bool) {
	v = field.Norm(v)
	if v == "" {
		return time.Time{}, false
	}
	if layout, ok := b.table.DateLayouts[b.table.ChangeColumn]; ok {
		if t, err := time.ParseInLocation(layout, v, time.UTC); err == nil {
			return t, true
		}
	}
	if t, err := field.Date(v); err == nil && !t.IsZero() {
		return t, true
	}
	return time.Time{}, false
}

// Err returns the first refusal or failure.
func (b *CheckpointBuilder) Err() error { return b.err }

// Rows returns how many rows were observed.
func (b *CheckpointBuilder) Rows() int { return b.rows }

// NewOrChanged returns how many observed rows were new or changed relative to
// the previous cursor.
func (b *CheckpointBuilder) NewOrChanged() int { return b.newRows }

// Checkpoint returns the advanced cursor.
//
// It never moves backwards: a partial pull, or a source that briefly serves a
// stale export, must not rewind a cursor and cause the next run to re-ingest
// from an earlier point. Monotonicity is the property that makes a re-run safe.
func (b *CheckpointBuilder) Checkpoint(now time.Time) (Checkpoint, error) {
	if b.err != nil {
		return Checkpoint{}, b.err
	}
	cp := Checkpoint{
		Table:        b.table.Name,
		LastChange:   b.previous.LastChange,
		ChangeColumn: b.table.ChangeColumn,
		MaxSequence:  b.previous.MaxSequence,
		RowsSeen:     b.rows,
		UpdatedAt:    now.UTC(),
	}
	if b.maxChange.After(cp.LastChange) {
		cp.LastChange = b.maxChange.UTC()
	}
	if compareSequence(b.maxSequence, cp.MaxSequence) > 0 {
		cp.MaxSequence = b.maxSequence
	}
	return cp, nil
}

// compareSequence orders two Comptroller identifiers.
//
// They are zero-padded decimal strings of equal width in practice
// ("000019813"), so a plain string comparison is correct and preserves the
// padding. Different widths are compared by length first, which is what a
// numeric comparison would do, so a widening of the identifier format does not
// silently order 9 above 10.
func compareSequence(a, b string) int {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	switch {
	case a == b:
		return 0
	case a == "":
		return -1
	case b == "":
		return 1
	}
	if na, nb := isDigits(a), isDigits(b); na && nb {
		ta, tb := strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if len(ta) != len(tb) {
			if len(ta) > len(tb) {
				return 1
			}
			return -1
		}
	}
	return strings.Compare(a, b)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
