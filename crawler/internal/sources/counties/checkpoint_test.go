package counties_test

import (
	"context"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/sources/counties"
)

func date(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func TestCheckpointAdvance(t *testing.T) {
	now := testNow // 2026-08-08T12:00Z

	tests := []struct {
		name    string
		start   string
		event   time.Time
		want    string
		changed bool
	}{
		{name: "first advance", start: "", event: date(2026, 8, 6), want: "2026-08-06", changed: true},
		{name: "forward", start: "2026-07-01", event: date(2026, 8, 6), want: "2026-08-06", changed: true},
		{name: "never regresses", start: "2026-08-06", event: date(2026, 7, 1), want: "2026-08-06", changed: false},
		{name: "same date is a no-op", start: "2026-08-06", event: date(2026, 8, 6), want: "2026-08-06", changed: false},
		{
			// The live trap this exists for: Harris County publishes a
			// placeholder meeting dated 2026-12-31 while it is August. The
			// cursor must not vault past every agenda between now and then.
			name: "future event clamps to today", start: "2026-07-01",
			event: date(2026, 12, 31), want: "2026-08-08", changed: true,
		},
		{name: "zero event date is a no-op", start: "2026-07-01", event: time.Time{}, want: "2026-07-01", changed: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cp := counties.Checkpoint{LastEventDate: tt.start}
			got, changed := cp.Advance(tt.event, now)
			if changed != tt.changed {
				t.Errorf("changed = %v, want %v", changed, tt.changed)
			}
			if got.LastEventDate != tt.want {
				t.Errorf("LastEventDate = %q, want %q", got.LastEventDate, tt.want)
			}
		})
	}
}

func TestCheckpointRoundTrip(t *testing.T) {
	ctx := context.Background()
	state := newMemState()

	// Missing checkpoint: zero value, no error.
	cp, err := counties.LoadCheckpoint(ctx, state, "harriscountytx")
	if err != nil {
		t.Fatalf("load missing: %v", err)
	}
	if _, ok := cp.Date(); ok {
		t.Fatal("missing checkpoint must have no date")
	}

	// Save and reload, keyed per client so two clients cannot clobber each
	// other.
	if err := counties.SaveCheckpoint(ctx, state, "harriscountytx", counties.Checkpoint{LastEventDate: "2026-08-06"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := counties.SaveCheckpoint(ctx, state, "cityofdallas", counties.Checkpoint{LastEventDate: "2026-07-01"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	cp, err = counties.LoadCheckpoint(ctx, state, "harriscountytx")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cp.LastEventDate != "2026-08-06" {
		t.Fatalf("LastEventDate = %q, want 2026-08-06", cp.LastEventDate)
	}
	other, _ := counties.LoadCheckpoint(ctx, state, "cityofdallas")
	if other.LastEventDate != "2026-07-01" {
		t.Fatalf("cross-client clobber: %q", other.LastEventDate)
	}

	// Corrupt checkpoint degrades to "no cursor", never to a wedged source.
	if err := state.PutCheckpoint(ctx, counties.CheckpointKey("harriscountytx"), []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	cp, err = counties.LoadCheckpoint(ctx, state, "harriscountytx")
	if err != nil {
		t.Fatalf("corrupt checkpoint must not error: %v", err)
	}
	if _, ok := cp.Date(); ok {
		t.Fatal("corrupt checkpoint must have no date")
	}

	// Nil state store is tolerated: local runs without one still crawl.
	if _, err := counties.LoadCheckpoint(ctx, nil, "x"); err != nil {
		t.Fatalf("nil state load: %v", err)
	}
	if err := counties.SaveCheckpoint(ctx, nil, "x", counties.Checkpoint{}); err != nil {
		t.Fatalf("nil state save: %v", err)
	}
}

func TestCatalog(t *testing.T) {
	seen := map[string]bool{}
	for _, cl := range counties.DefaultCatalog {
		if cl.Slug == "" || cl.Name == "" {
			t.Errorf("catalog entry %+v missing slug or name", cl)
		}
		if seen[cl.Slug] {
			t.Errorf("duplicate catalog slug %q", cl.Slug)
		}
		seen[cl.Slug] = true
		if cl.Verified == "" {
			t.Errorf("catalog entry %s has no Verified date — live claims must be dated", cl.Slug)
		}
		if cl.Jurisdiction != counties.JurisdictionCounty && cl.Jurisdiction != counties.JurisdictionCity {
			t.Errorf("catalog entry %s has jurisdiction %q", cl.Slug, cl.Jurisdiction)
		}
		if cl.PrimaryBodyID == 0 || cl.PrimaryBodyName == "" {
			t.Errorf("catalog entry %s has no primary body", cl.Slug)
		}
	}
	for _, u := range counties.KnownUnavailable {
		if u.Slug == "" || u.Reason == "" || u.VerifiedOn == "" {
			t.Errorf("unavailable entry %+v is missing evidence", u)
		}
		if seen[u.Slug] {
			t.Errorf("slug %q is both in the catalog and known-unavailable", u.Slug)
		}
	}
}
