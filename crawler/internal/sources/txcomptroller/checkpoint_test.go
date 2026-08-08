package txcomptroller_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	tx "github.com/matt/energy-crawler/internal/sources/txcomptroller"
)

var cpNow = time.Date(2026, 8, 6, 9, 0, 0, 0, time.UTC)

func TestCheckpoint_advancesOnLstUpdTsNotOnUpdatedAt(t *testing.T) {
	t.Parallel()
	// These three rows are shaped exactly like the live Chapter 380 export.
	// Every row carries the same `updatedAt` because the Comptroller reloads
	// the whole table nightly, while `lst_upd_ts` is the row's real change time
	// and spans four years. A cursor built on `updatedAt` would advance to
	// 2026-08-05 on the first run and then see nothing ever again.
	rows := []map[string]string{
		{
			"Agreement Number": "0000040",
			"lst_upd_ts":       "2022-01-04 04:33:00",
			"createdAt":        "2026-02-17T12:01:50.000Z",
			"updatedAt":        "2026-08-05T11:22:02.000Z",
		},
		{
			"Agreement Number": "0000047",
			"lst_upd_ts":       "2024-06-11 09:15:00",
			"createdAt":        "2026-02-17T12:01:38.000Z",
			"updatedAt":        "2026-08-05T11:21:48.000Z",
		},
		{
			"Agreement Number": "0009912",
			"lst_upd_ts":       "2026-08-04 11:37:00",
			"createdAt":        "2026-02-17T12:02:10.000Z",
			"updatedAt":        "2026-08-05T11:22:06.000Z",
		},
	}

	tbl := tx.MustLookup(tx.TableCh380)
	if tbl.ChangeColumn != "lst_upd_ts" {
		t.Fatalf("Chapter 380 change column is %q, want lst_upd_ts", tbl.ChangeColumn)
	}

	b := tx.NewCheckpointBuilder(tbl, tx.Checkpoint{})
	for _, r := range rows {
		b.Observe(r)
	}
	cp, err := b.Checkpoint(cpNow)
	if err != nil {
		t.Fatalf("Checkpoint error = %v", err)
	}

	want := time.Date(2026, 8, 4, 11, 37, 0, 0, time.UTC)
	if !cp.LastChange.Equal(want) {
		t.Errorf("LastChange = %s, want %s (the maximum lst_upd_ts)", cp.LastChange, want)
	}
	// The failure mode this exists to prevent.
	reload := time.Date(2026, 8, 5, 11, 22, 2, 0, time.UTC)
	if cp.LastChange.Equal(reload) {
		t.Error("the cursor advanced to the nightly reload time; it must track lst_upd_ts")
	}
	if cp.ChangeColumn != "lst_upd_ts" {
		t.Errorf("ChangeColumn = %q, want it recorded on the cursor", cp.ChangeColumn)
	}
	if cp.MaxSequence != "0009912" {
		t.Errorf("MaxSequence = %q, want 0009912 with its padding intact", cp.MaxSequence)
	}
	if cp.RowsSeen != 3 {
		t.Errorf("RowsSeen = %d, want 3", cp.RowsSeen)
	}
	if !cp.UpdatedAt.Equal(cpNow) {
		t.Errorf("UpdatedAt = %s, want our own clock", cp.UpdatedAt)
	}
}

func TestCheckpoint_refusesAForbiddenChangeColumn(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"updatedAt", "createdAt", "updated_at", "created_at", "UPDATEDAT"} {
		t.Run(bad, func(t *testing.T) {
			t.Parallel()
			if !tx.IsForbiddenCheckpointField(bad) {
				t.Fatalf("IsForbiddenCheckpointField(%q) = false", bad)
			}
			tbl := tx.MustLookup(tx.TableCh380)
			tbl.ChangeColumn = bad
			b := tx.NewCheckpointBuilder(tbl, tx.Checkpoint{})
			b.Observe(map[string]string{bad: "2026-08-05T11:22:02Z"})
			if _, err := b.Checkpoint(cpNow); !errors.Is(err, tx.ErrForbiddenCheckpointField) {
				t.Fatalf("error = %v, want one wrapping ErrForbiddenCheckpointField", err)
			}
			if !errors.Is(b.Err(), tx.ErrForbiddenCheckpointField) {
				t.Errorf("Err() = %v", b.Err())
			}
		})
	}
	if tx.IsForbiddenCheckpointField("lst_upd_ts") || tx.IsForbiddenCheckpointField("Submission Date") {
		t.Error("a legitimate change column was rejected")
	}
}

func TestCheckpoint_neverMovesBackwards(t *testing.T) {
	t.Parallel()
	tbl := tx.MustLookup(tx.TableCh380)
	previous := tx.Checkpoint{
		Table:       tx.TableCh380,
		LastChange:  time.Date(2026, 8, 4, 11, 37, 0, 0, time.UTC),
		MaxSequence: "0009912",
	}
	// A partial or stale export arrives carrying only old rows.
	b := tx.NewCheckpointBuilder(tbl, previous)
	b.Observe(map[string]string{"Agreement Number": "0000040", "lst_upd_ts": "2022-01-04 04:33:00"})
	cp, err := b.Checkpoint(cpNow)
	if err != nil {
		t.Fatal(err)
	}
	if !cp.LastChange.Equal(previous.LastChange) {
		t.Errorf("LastChange rewound to %s from %s", cp.LastChange, previous.LastChange)
	}
	if cp.MaxSequence != previous.MaxSequence {
		t.Errorf("MaxSequence rewound to %q from %q", cp.MaxSequence, previous.MaxSequence)
	}
	if b.NewOrChanged() != 0 {
		t.Errorf("NewOrChanged = %d, want 0 for an all-old export", b.NewOrChanged())
	}
}

func TestCheckpoint_detectsNewRowsByEitherCursor(t *testing.T) {
	t.Parallel()
	tbl := tx.MustLookup(tx.TableCh380)
	previous := tx.Checkpoint{
		Table:       tx.TableCh380,
		LastChange:  time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		MaxSequence: "0005000",
	}
	cases := []struct {
		name string
		row  map[string]string
		want bool
	}{
		{"newer change time", map[string]string{"Agreement Number": "0000040", "lst_upd_ts": "2026-01-01 00:00:00"}, true},
		{"higher sequence only", map[string]string{"Agreement Number": "0009999", "lst_upd_ts": "2024-01-01 00:00:00"}, true},
		{"blank change time but higher sequence", map[string]string{"Agreement Number": "0009999", "lst_upd_ts": ""}, true},
		{"older and lower", map[string]string{"Agreement Number": "0000040", "lst_upd_ts": "2024-01-01 00:00:00"}, false},
		{"entirely blank row", map[string]string{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := tx.NewCheckpointBuilder(tbl, previous)
			if got := b.Observe(tc.row); got != tc.want {
				t.Errorf("Observe(%v) = %v, want %v", tc.row, got, tc.want)
			}
		})
	}
}

func TestCheckpoint_parsesEachTablesOwnDateFormat(t *testing.T) {
	t.Parallel()
	// The two families disagree in the same database: Chapter 380 writes
	// 2006-01-02 and Chapter 312 writes 01/02/2006. Parsing 06/08/2026 with the
	// wrong layout yields a date that is off by months, or none at all.
	cases := []struct {
		table  tx.TableName
		column string
		value  string
		want   time.Time
	}{
		{tx.TableCh380, "lst_upd_ts", "2026-08-04 11:37:00", time.Date(2026, 8, 4, 11, 37, 0, 0, time.UTC)},
		{tx.TableReinvestmentZone, "Submission Date", "06/10/2026", time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)},
		{tx.TableAbatement, "Submission Date", "12/31/2025", time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC)},
	}
	for _, tc := range cases {
		t.Run(string(tc.table), func(t *testing.T) {
			t.Parallel()
			tbl := tx.MustLookup(tc.table)
			b := tx.NewCheckpointBuilder(tbl, tx.Checkpoint{})
			b.Observe(map[string]string{tbl.ChangeColumn: tc.value, tbl.SequenceColumn: "1"})
			cp, err := b.Checkpoint(cpNow)
			if err != nil {
				t.Fatal(err)
			}
			if !cp.LastChange.Equal(tc.want) {
				t.Errorf("LastChange = %s, want %s", cp.LastChange, tc.want)
			}
		})
	}
}

func TestCheckpoint_tableWithNoChangeColumnStillTracksSequence(t *testing.T) {
	t.Parallel()
	// JETI exposes no change column at all, so the sequence cursor is the only
	// one available. It must still work rather than erroring.
	tbl := tx.MustLookup(tx.TableJETI)
	if tbl.ChangeColumn != "" {
		t.Fatalf("JETI ChangeColumn = %q, want empty", tbl.ChangeColumn)
	}
	b := tx.NewCheckpointBuilder(tbl, tx.Checkpoint{})
	for _, id := range []string{"J0001", "J0038", "J0002"} {
		b.Observe(map[string]string{"id": id})
	}
	cp, err := b.Checkpoint(cpNow)
	if err != nil {
		t.Fatal(err)
	}
	if cp.MaxSequence != "J0038" {
		t.Errorf("MaxSequence = %q, want J0038", cp.MaxSequence)
	}
	if !cp.LastChange.IsZero() {
		t.Errorf("LastChange = %s, want zero with no change column", cp.LastChange)
	}
}

func TestCheckpointState_roundTripsAndTreatsAbsentAsFirstRun(t *testing.T) {
	t.Parallel()
	empty, err := tx.LoadCheckpointState(nil)
	if err != nil {
		t.Fatalf("LoadCheckpointState(nil) error = %v, want a first-run state", err)
	}
	if got := empty.Get(tx.TableCh380); got.Table != tx.TableCh380 || !got.LastChange.IsZero() {
		t.Errorf("first-run cursor = %+v", got)
	}

	empty.Set(tx.Checkpoint{
		Table:        tx.TableCh380,
		LastChange:   time.Date(2026, 8, 4, 11, 37, 0, 0, time.UTC),
		ChangeColumn: "lst_upd_ts",
		MaxSequence:  "0009912",
	})
	encoded, err := empty.Encode()
	if err != nil {
		t.Fatal(err)
	}
	back, err := tx.LoadCheckpointState(encoded)
	if err != nil {
		t.Fatal(err)
	}
	got := back.Get(tx.TableCh380)
	if got.MaxSequence != "0009912" || got.ChangeColumn != "lst_upd_ts" {
		t.Errorf("round trip lost data: %+v", got)
	}
	if !strings.Contains(string(encoded), "lst_upd_ts") {
		t.Error("encoded state does not name the change column")
	}
	if _, err := tx.LoadCheckpointState([]byte("{not json")); err == nil {
		t.Error("corrupt checkpoint state must be an error, not a silent reset")
	}
}

func TestCheckpoint_sequenceComparisonHandlesPaddingAndWidth(t *testing.T) {
	t.Parallel()
	tbl := tx.MustLookup(tx.TableReinvestmentZone)
	cases := []struct {
		name     string
		previous string
		ids      []string
		want     string
	}{
		{"zero padded", "", []string{"000019813", "000009999", "000019800"}, "000019813"},
		{"wider number wins over lexical order", "", []string{"0000099", "0000100"}, "0000100"},
		{"unpadded numbers compare numerically", "", []string{"9", "10", "2"}, "10"},
		{"previous is kept when nothing is higher", "000019813", []string{"000000001"}, "000019813"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := tx.NewCheckpointBuilder(tbl, tx.Checkpoint{MaxSequence: tc.previous})
			for _, id := range tc.ids {
				b.Observe(map[string]string{"Record ID": id})
			}
			cp, err := b.Checkpoint(cpNow)
			if err != nil {
				t.Fatal(err)
			}
			if cp.MaxSequence != tc.want {
				t.Errorf("MaxSequence = %q, want %q", cp.MaxSequence, tc.want)
			}
		})
	}
}

func TestTableRegistry_isInternallyConsistent(t *testing.T) {
	t.Parallel()
	all := tx.Tables()
	if len(all) != 5 {
		t.Fatalf("registry has %d tables, want 5", len(all))
	}
	for _, tbl := range all {
		if err := tbl.Validate(); err != nil {
			t.Errorf("table %s: %v", tbl.Name, err)
		}
	}
	// Crawl order must put the early signals first: a run cut short by a
	// deadline should already have fetched what matters.
	if tx.TableOrder[0] != tx.TableReinvestmentZone {
		t.Errorf("crawl order starts with %s, want the reinvestment zones", tx.TableOrder[0])
	}
	zone := tx.MustLookup(tx.TableReinvestmentZone)
	if !zone.EarlySignal {
		t.Error("reinvestment zones must be flagged as an early signal")
	}
	abate := tx.MustLookup(tx.TableAbatement)
	if abate.EarlySignal {
		t.Error("chapter 312 abatements must NOT be flagged as an early signal")
	}
	if !strings.Contains(strings.ToLower(strings.Join(abate.Caveats, " ")), "not an early signal") {
		t.Error("the abatement table's lag must be stated in its caveats")
	}
	if !tx.MustLookup(tx.TableJETI).ExcludesDataCenters {
		t.Error("JETI must record its statutory data-center exclusion")
	}
	if tx.MustLookup(tx.TableJETI).HasCSVMirror {
		t.Error("JETI has no working CSV mirror; its advertised link returns AccessDenied")
	}
	if _, ok := tx.Lookup("nope"); ok {
		t.Error("Lookup returned a table for an unknown name")
	}
}

func TestTable_prefersTheDetailCSVExport(t *testing.T) {
	t.Parallel()
	zone := tx.MustLookup(tx.TableReinvestmentZone)
	got := zone.PreferredCSVURL(tx.DefaultCSVBase)
	// The plain export omits Zone Created Date, Property Type and Zone Type,
	// and Zone Created Date is what the early-signal claim rests on.
	if !strings.HasSuffix(got, "ch312-abatement-zone-detail.csv") {
		t.Errorf("PreferredCSVURL = %q, want the -detail export", got)
	}
	if len(zone.CSVURLs(tx.DefaultCSVBase)) != 2 {
		t.Errorf("CSVURLs = %v, want both exports", zone.CSVURLs(tx.DefaultCSVBase))
	}
	if got := tx.MustLookup(tx.TableJETI).PreferredCSVURL(tx.DefaultCSVBase); got != "" {
		t.Errorf("JETI PreferredCSVURL = %q, want empty", got)
	}
}
