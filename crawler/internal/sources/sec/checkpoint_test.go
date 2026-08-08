package sec_test

import (
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/sources/sec"
)

func TestCheckpointState_roundTrip(t *testing.T) {
	t.Parallel()
	s := &sec.CheckpointState{Version: 1, Queries: map[string]sec.Checkpoint{}}
	s.Set(sec.Checkpoint{
		Query:        "interconnection-agreement",
		LastFileDate: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC),
		HitsSeen:     42,
		UpdatedAt:    time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC),
	})
	b, err := s.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	back, err := sec.LoadCheckpointState(b)
	if err != nil {
		t.Fatalf("LoadCheckpointState: %v", err)
	}
	cp := back.Get("interconnection-agreement")
	if !cp.LastFileDate.Equal(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)) || cp.HitsSeen != 42 {
		t.Errorf("round trip lost data: %+v", cp)
	}
}

func TestLoadCheckpointState_absentIsFirstRun(t *testing.T) {
	t.Parallel()
	s, err := sec.LoadCheckpointState(nil)
	if err != nil {
		t.Fatalf("LoadCheckpointState(nil): %v", err)
	}
	cp := s.Get("power-purchase-agreement")
	if !cp.LastFileDate.IsZero() {
		t.Errorf("first-run cursor is not zero: %+v", cp)
	}
	if cp.Query != "power-purchase-agreement" {
		t.Errorf("cursor query = %q", cp.Query)
	}
}

func TestLoadCheckpointState_garbageIsAnError(t *testing.T) {
	t.Parallel()
	if _, err := sec.LoadCheckpointState([]byte("{not json")); err == nil {
		t.Fatal("LoadCheckpointState accepted garbage")
	}
}

func TestCheckpointAdvanced_monotonic(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	cp := sec.Checkpoint{
		Query:        "combined-cycle",
		LastFileDate: time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC),
	}
	// A replay of an older window must not rewind the cursor.
	older := cp.Advanced(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), 3, now)
	if !older.LastFileDate.Equal(cp.LastFileDate) {
		t.Errorf("cursor moved backwards to %s", older.LastFileDate)
	}
	if older.HitsSeen != 3 || !older.UpdatedAt.Equal(now) {
		t.Errorf("bookkeeping not updated: %+v", older)
	}
	newer := cp.Advanced(time.Date(2026, 8, 7, 0, 0, 0, 0, time.UTC), 9, now)
	if !newer.LastFileDate.Equal(time.Date(2026, 8, 7, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("cursor did not advance: %+v", newer)
	}
	// The zero time (a pull with no parseable file dates) is a no-op.
	zero := cp.Advanced(time.Time{}, 0, now)
	if !zero.LastFileDate.Equal(cp.LastFileDate) {
		t.Errorf("zero max date moved the cursor: %+v", zero)
	}
}
