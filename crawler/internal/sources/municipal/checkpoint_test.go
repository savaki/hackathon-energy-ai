package municipal_test

import (
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/sources/municipal"
)

func TestLoadCheckpointState_absentIsFirstRun(t *testing.T) {
	t.Parallel()
	for _, b := range [][]byte{nil, {}} {
		s, err := municipal.LoadCheckpointState(b)
		if err != nil {
			t.Fatalf("LoadCheckpointState(%v): %v", b, err)
		}
		if s.Version != 1 || s.Datasets == nil {
			t.Errorf("state = %+v, want initialised empty v1", s)
		}
	}
}

func TestLoadCheckpointState_garbageIsAnError(t *testing.T) {
	t.Parallel()
	if _, err := municipal.LoadCheckpointState([]byte("not json")); err == nil {
		t.Fatal("corrupt state decoded without error; a silent reset would re-crawl from the backfill start")
	}
}

func TestCheckpointState_roundTrip(t *testing.T) {
	t.Parallel()
	s := &municipal.CheckpointState{Version: 1, Datasets: map[string]municipal.Checkpoint{}}
	cp := municipal.Checkpoint{
		Dataset:     municipal.Austin.Key(),
		LastApplied: "2026-08-03T00:00:00.000",
		RowsSeen:    2,
		UpdatedAt:   testTime,
	}
	s.Set(cp)
	b, err := s.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	loaded, err := municipal.LoadCheckpointState(b)
	if err != nil {
		t.Fatalf("LoadCheckpointState: %v", err)
	}
	if got := loaded.Get(municipal.Austin.Key()); got != cp {
		t.Errorf("round-trip = %+v, want %+v", got, cp)
	}
}

func TestCheckpointState_getMissingReturnsZeroCursor(t *testing.T) {
	t.Parallel()
	s := &municipal.CheckpointState{Version: 1, Datasets: map[string]municipal.Checkpoint{}}
	got := s.Get("nowhere/0000-0000")
	if got.Dataset != "nowhere/0000-0000" || got.LastApplied != "" {
		t.Errorf("Get(missing) = %+v, want a zero cursor naming the dataset", got)
	}
}

func TestCheckpoint_advanceIsMonotonic(t *testing.T) {
	t.Parallel()
	cp := municipal.Checkpoint{Dataset: "d", LastApplied: "2026-08-03T00:00:00.000"}

	later := cp.Advance("2026-08-05T00:00:00.000", 7, testTime)
	if later.LastApplied != "2026-08-05T00:00:00.000" {
		t.Errorf("later candidate did not advance: %+v", later)
	}
	if later.RowsSeen != 7 || !later.UpdatedAt.Equal(testTime) {
		t.Errorf("bookkeeping not recorded: %+v", later)
	}

	// An earlier page parsed after a later one — the out-of-order case queue
	// fan-out makes routine — must not rewind the cursor.
	earlier := later.Advance("2026-07-02T00:00:00.000", 1, testTime.Add(time.Hour))
	if earlier.LastApplied != "2026-08-05T00:00:00.000" {
		t.Errorf("cursor rewound to %q; a replay would re-open a window already covered", earlier.LastApplied)
	}

	// An empty candidate (a page whose rows carried no applieddate) is a
	// no-op on the cursor, not a reset.
	if got := later.Advance("", 0, testTime); got.LastApplied != later.LastApplied {
		t.Errorf("empty candidate changed the cursor: %+v", got)
	}
}

func TestCompareApplied(t *testing.T) {
	t.Parallel()
	tests := []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"", "2026-08-03T00:00:00.000", -1},
		{"2026-08-03T00:00:00.000", "", 1},
		{"2026-08-03T00:00:00.000", "2026-08-03T00:00:00.000", 0},
		{"2026-08-03T00:00:00.000", "2026-08-05T00:00:00.000", -1},
		{"2027-01-01T00:00:00.000", "2026-12-31T23:59:59.000", 1},
		{" 2026-08-03T00:00:00.000 ", "2026-08-03T00:00:00.000", 0},
	}
	for _, tt := range tests {
		if got := municipal.CompareApplied(tt.a, tt.b); got != tt.want {
			t.Errorf("CompareApplied(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}
