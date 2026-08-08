package counties

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// CheckpointLayout is the date format inside a stored [Checkpoint] and in job
// params. ISO dates sort and compare correctly; the OData literal the API
// wants is built from this at request time.
const CheckpointLayout = "2006-01-02"

// Checkpoint is the per-client cursor a run resumes from, stored as opaque
// JSON through [core.StateStore] under [CheckpointKey].
type Checkpoint struct {
	// LastEventDate is the most recent *past* meeting date already captured,
	// as YYYY-MM-DD. Two deliberate properties:
	//
	// Inclusive resume — the next run re-queries from this date, not the day
	// after. Minutes, actions and late agenda revisions land on a meeting
	// after its date passes, and records are keyed on (client, event, item),
	// so re-reading a day is an upsert, never a duplicate.
	//
	// Never in the future — Legistar publishes meetings months ahead (a
	// placeholder Harris County meeting dated 2026-12-31 was live on
	// 2026-08-08 while "now" was August). A cursor that vaulted to the
	// furthest scheduled date would skip every agenda posted between now and
	// then, which is precisely the window this source exists to watch.
	// [Advance] enforces the clamp.
	LastEventDate string `json:"last_event_date,omitempty"`
	// LastRun is when the checkpoint was last advanced, for operator
	// diagnostics only. Nothing keys off it.
	LastRun time.Time `json:"last_run,omitempty"`
}

// Date returns LastEventDate parsed, and false when unset or malformed.
func (c Checkpoint) Date() (time.Time, bool) {
	if c.LastEventDate == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(CheckpointLayout, c.LastEventDate)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// Advance returns a checkpoint moved forward to eventDate, subject to the two
// invariants: never past today (see [Checkpoint.LastEventDate]) and never
// backwards, so pages parsed out of order — the normal case with a fan-out —
// cannot regress the cursor. It reports whether anything changed.
func (c Checkpoint) Advance(eventDate, now time.Time) (Checkpoint, bool) {
	if eventDate.IsZero() {
		return c, false
	}
	today := now.UTC().Truncate(24 * time.Hour)
	if eventDate.After(today) {
		eventDate = today
	}
	if cur, ok := c.Date(); ok && !eventDate.After(cur) {
		return c, false
	}
	c.LastEventDate = eventDate.Format(CheckpointLayout)
	c.LastRun = now.UTC()
	return c, true
}

// CheckpointKey is the state-store key for one client's cursor. Per-client
// keys rather than one blob: two clients' parse jobs run concurrently in
// Lambda, and a shared read-modify-write blob would lose one of them.
func CheckpointKey(client string) string {
	return NameLegistar + ":" + client
}

// LoadCheckpoint reads a client's cursor. A missing, empty or unparseable
// checkpoint returns the zero Checkpoint with a nil error: "no cursor" and
// "corrupt cursor" both mean the same thing operationally — fall back to the
// configured lookback — and failing the run would wedge the client until
// someone hand-edited the state store.
func LoadCheckpoint(ctx context.Context, state core.StateStore, client string) (Checkpoint, error) {
	if state == nil {
		return Checkpoint{}, nil
	}
	raw, err := state.GetCheckpoint(ctx, CheckpointKey(client))
	if err != nil {
		return Checkpoint{}, fmt.Errorf("counties: reading checkpoint for %s: %w", client, err)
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

// SaveCheckpoint writes a client's cursor.
//
// Callers must only call this after the records for the covered events have
// been written successfully. Advancing on a failed parse would skip meetings
// permanently, which is the one failure mode a checkpoint must never have.
func SaveCheckpoint(ctx context.Context, state core.StateStore, client string, c Checkpoint) error {
	if state == nil {
		return nil
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("counties: encoding checkpoint for %s: %w", client, err)
	}
	if err := state.PutCheckpoint(ctx, CheckpointKey(client), raw); err != nil {
		return fmt.Errorf("counties: writing checkpoint for %s: %w", client, err)
	}
	return nil
}
