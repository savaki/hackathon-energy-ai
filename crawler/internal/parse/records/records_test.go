package records_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// memStore is an in-memory [records.ObjectPutter]. It is deliberately not the
// production store: these tests must not depend on internal/store.
type memStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	meta    map[string]map[string]string
	order   []string
	failOn  string // key prefix that should return an error
}

func newMemStore() *memStore {
	return &memStore{objects: map[string][]byte{}, meta: map[string]map[string]string{}}
}

func (m *memStore) Put(_ context.Context, key string, r io.Reader, meta map[string]string) error {
	// Read outside the lock, but consult failOn inside it: two writers sharing
	// a partition is now a tested configuration, and an unsynchronised read
	// here would be a data race in the harness rather than in the code.
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failOn != "" && strings.Contains(key, m.failOn) {
		return fmt.Errorf("simulated store failure for %s", key)
	}
	if _, seen := m.objects[key]; !seen {
		m.order = append(m.order, key)
	}
	m.objects[key] = b
	m.meta[key] = meta
	return nil
}

func (m *memStore) get(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[key]
	return b, ok
}

func (m *memStore) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]string(nil), m.order...)
	sort.Strings(out)
	return out
}

func TestRecordID_deterministicAcrossCalls(t *testing.T) {
	t.Parallel()
	a := records.RecordID("ercot", "gis_large_gen", "24INR0123")
	b := records.RecordID("ercot", "gis_large_gen", "24INR0123")
	if a != b {
		t.Fatalf("RecordID not deterministic: %s != %s", a, b)
	}
	if len(a) != 64 {
		t.Errorf("RecordID length = %d, want 64 hex chars", len(a))
	}
}

func TestRecordID_distinguishesEveryInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		source  string
		dataset string
		key     []string
	}{
		{"baseline", "ercot", "gis_large_gen", []string{"24INR0123"}},
		{"other source", "caiso", "gis_large_gen", []string{"24INR0123"}},
		{"other dataset", "ercot", "gis_small_gen", []string{"24INR0123"}},
		{"other key", "ercot", "gis_large_gen", []string{"24INR0124"}},
		{"composite key", "ercot", "gis_large_gen", []string{"24INR0123", "unit1"}},
		{"repartitioned key ab|c", "ercot", "gis_large_gen", []string{"AB", "C"}},
		{"repartitioned key a|bc", "ercot", "gis_large_gen", []string{"A", "BC"}},
		{"concatenated key abc", "ercot", "gis_large_gen", []string{"ABC"}},
		{"empty key part matters", "ercot", "gis_large_gen", []string{"", "ABC"}},
	}
	seen := map[string]string{}
	for _, c := range cases {
		id := records.RecordID(c.source, c.dataset, c.key...)
		if prev, dup := seen[id]; dup {
			t.Errorf("RecordID collision between %q and %q", prev, c.name)
		}
		seen[id] = c.name
	}
}

func TestRecordID_normalisesPaddedKeys(t *testing.T) {
	t.Parallel()
	padded := records.RecordID("tceq", "permits", "  PSD-TX-1234   ")
	trimmed := records.RecordID("tceq", "permits", "PSD-TX-1234")
	if padded != trimmed {
		t.Error("padded and trimmed key parts must produce the same RecordID")
	}
	newlined := records.RecordID("tceq", "permits", "PSD-TX\n1234")
	if newlined != records.RecordID("tceq", "permits", "PSD-TX 1234") {
		t.Error("embedded newline should normalise to a single space")
	}
}

func TestContentHash_stableAndSensitive(t *testing.T) {
	t.Parallel()
	type payload struct {
		INR string  `json:"inr"`
		MW  float64 `json:"mw"`
	}
	h1, err := records.ContentHash(payload{"24INR0123", -15.5})
	if err != nil {
		t.Fatalf("ContentHash: %v", err)
	}
	h2, _ := records.ContentHash(payload{"24INR0123", -15.5})
	if h1 != h2 {
		t.Fatal("ContentHash not stable for equal payloads")
	}
	h3, _ := records.ContentHash(payload{"24INR0123", -15.6})
	if h1 == h3 {
		t.Fatal("ContentHash did not change with the payload")
	}
	// Map key order must not matter: encoding/json sorts keys.
	m1, _ := records.ContentHash(map[string]any{"a": 1, "b": 2})
	m2, _ := records.ContentHash(map[string]any{"b": 2, "a": 1})
	if m1 != m2 {
		t.Fatal("ContentHash depends on map iteration order")
	}
}

func TestCanonicalJSON_doesNotEscapeHTML(t *testing.T) {
	t.Parallel()
	b, err := records.CanonicalJSON(map[string]string{"name": "Smith & Sons <TX>"})
	if err != nil {
		t.Fatalf("CanonicalJSON: %v", err)
	}
	if strings.Contains(string(b), `\\u0026`) || strings.Contains(string(b), `\\u003c`) {
		t.Errorf("CanonicalJSON HTML-escaped output: %s", b)
	}
	if !strings.Contains(string(b), "Smith & Sons <TX>") {
		t.Errorf("CanonicalJSON did not preserve the literal text: %s", b)
	}
	if bytes.HasSuffix(b, []byte("\n")) {
		t.Error("CanonicalJSON must not append a newline")
	}
}

func TestHashBytes_matchesKnownVector(t *testing.T) {
	t.Parallel()
	// sha256("") — guards against an accidental change of hash function.
	if got := records.HashBytes(nil); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Errorf("HashBytes(nil) = %s", got)
	}
}

// testPartition is the dt= partition every writer test uses. Passing it
// explicitly is now required — see BatchConfig.Partition.
var testPartition = time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)

func testBuilder() records.Builder {
	return records.Builder{
		Source:        "ercot",
		Dataset:       "gis_large_gen",
		SourceURL:     "https://www.ercot.com/misapp/GetReports.do?reportTypeId=15933",
		ArtifactKey:   "raw/ercot/gis_large_gen/2026/08/05/abc123def456-GIS_Report.xlsx",
		FetchedAt:     time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC),
		SchemaVersion: 1,
	}
}

func TestBuilderEnvelope_populatesProvenance(t *testing.T) {
	t.Parallel()
	b := testBuilder()
	observed := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	env, err := b.Envelope([]string{"24INR0123"}, observed, map[string]any{"inr": "24INR0123"})
	if err != nil {
		t.Fatalf("Envelope: %v", err)
	}
	if env.RecordID != records.RecordID("ercot", "gis_large_gen", "24INR0123") {
		t.Error("RecordID does not match RecordID()")
	}
	if env.Source != "ercot" || env.Dataset != "gis_large_gen" {
		t.Error("source/dataset not carried through")
	}
	if !env.ObservedAt.Equal(observed) {
		t.Errorf("ObservedAt = %v, want %v", env.ObservedAt, observed)
	}
	if env.ContentHash == "" {
		t.Error("ContentHash empty")
	}
	if env.SchemaVersion != 1 {
		t.Errorf("SchemaVersion = %d", env.SchemaVersion)
	}
}

func TestBuilderEnvelope_defaultsSchemaVersionToOne(t *testing.T) {
	t.Parallel()
	b := testBuilder()
	b.SchemaVersion = 0
	env, err := b.Envelope([]string{"k"}, time.Time{}, struct{}{})
	if err != nil {
		t.Fatalf("Envelope: %v", err)
	}
	if env.SchemaVersion != 1 {
		t.Errorf("SchemaVersion = %d, want 1", env.SchemaVersion)
	}
}

func TestBuilderEnvelope_missingProvenance_rejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mutate  func(*records.Builder)
		wantStr string
	}{
		{"no source url", func(b *records.Builder) { b.SourceURL = "" }, "source_url"},
		{"no fetched at", func(b *records.Builder) { b.FetchedAt = time.Time{} }, "fetched_at"},
		{"no source", func(b *records.Builder) { b.Source = "" }, "source"},
		{"no dataset", func(b *records.Builder) { b.Dataset = "" }, "dataset"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := testBuilder()
			tt.mutate(&b)
			_, err := b.Envelope([]string{"k"}, time.Time{}, struct{}{})
			if err == nil {
				t.Fatal("expected validation error")
			}
			if !errors.Is(err, records.ErrInvalidEnvelope) {
				t.Errorf("error %v does not wrap ErrInvalidEnvelope", err)
			}
			if !strings.Contains(err.Error(), tt.wantStr) {
				t.Errorf("error %q does not name the missing field %q", err, tt.wantStr)
			}
		})
	}
}

func TestBuilderEnvelope_unencodablePayload_errors(t *testing.T) {
	t.Parallel()
	b := testBuilder()
	_, err := b.Envelope([]string{"k"}, time.Time{}, make(chan int))
	if err == nil {
		t.Fatal("expected an encoding error for a channel payload")
	}
}

func writeN(t *testing.T, w *records.BatchWriter, b records.Builder, n int) {
	t.Helper()
	ctx := context.Background()
	for i := range n {
		env, err := b.Envelope([]string{fmt.Sprintf("24INR%04d", i)}, time.Time{},
			map[string]any{"inr": fmt.Sprintf("24INR%04d", i), "mw": float64(i)})
		if err != nil {
			t.Fatalf("Envelope %d: %v", i, err)
		}
		if err := w.Write(ctx, env); err != nil {
			t.Fatalf("Write %d: %v", i, err)
		}
	}
}

func TestBatchWriter_keyLayoutMatchesArchitecture(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	w, err := records.NewBatchWriter(store, records.BatchConfig{
		Source:    "ercot",
		Dataset:   "gis_large_gen",
		Partition: time.Date(2026, 8, 5, 23, 59, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("NewBatchWriter: %v", err)
	}
	writeN(t, w, testBuilder(), 3)
	if err := w.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	want := "records/ercot/gis_large_gen/dt=2026-08-05/part-0000.jsonl.gz"
	if got := store.keys(); len(got) != 1 || got[0] != want {
		t.Fatalf("keys = %v, want [%s]", got, want)
	}
	if got := w.Keys(); len(got) != 1 || got[0] != want {
		t.Errorf("w.Keys() = %v, want [%s]", got, want)
	}
	if w.Count() != 3 {
		t.Errorf("Count = %d, want 3", w.Count())
	}
}

func TestBatchWriter_rollsPartsAtRecordLimit(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	w, err := records.NewBatchWriter(store, records.BatchConfig{
		Source:            "ercot",
		Dataset:           "gis_large_gen",
		Partition:         time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC),
		MaxRecordsPerPart: 2,
	})
	if err != nil {
		t.Fatalf("NewBatchWriter: %v", err)
	}
	writeN(t, w, testBuilder(), 5)
	if err := w.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got := store.keys()
	want := []string{
		"records/ercot/gis_large_gen/dt=2026-08-05/part-0000.jsonl.gz",
		"records/ercot/gis_large_gen/dt=2026-08-05/part-0001.jsonl.gz",
		"records/ercot/gis_large_gen/dt=2026-08-05/part-0002.jsonl.gz",
	}
	if len(got) != len(want) {
		t.Fatalf("parts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("part %d = %s, want %s", i, got[i], want[i])
		}
	}
	// Parts must respect the limit: 2, 2, 1.
	for i, n := range []int{2, 2, 1} {
		b, _ := store.get(want[i])
		envs, err := records.ReadBatch(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("ReadBatch part %d: %v", i, err)
		}
		if len(envs) != n {
			t.Errorf("part %d has %d records, want %d", i, len(envs), n)
		}
	}
}

func TestBatchWriter_rollsPartsAtByteLimit(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	w, err := records.NewBatchWriter(store, records.BatchConfig{
		Source:               "ercot",
		Dataset:              "gis_large_gen",
		Partition:            time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC),
		MaxUncompressedBytes: 600, // one envelope is a few hundred bytes
	})
	if err != nil {
		t.Fatalf("NewBatchWriter: %v", err)
	}
	writeN(t, w, testBuilder(), 6)
	if err := w.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if len(store.keys()) < 2 {
		t.Fatalf("byte limit did not roll parts: keys = %v", store.keys())
	}
}

func TestBatchWriter_outputIsByteIdenticalAcrossRuns(t *testing.T) {
	t.Parallel()
	run := func() []byte {
		store := newMemStore()
		w, err := records.NewBatchWriter(store, records.BatchConfig{
			Source:    "ercot",
			Dataset:   "gis_large_gen",
			Partition: time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC),
		})
		if err != nil {
			t.Fatalf("NewBatchWriter: %v", err)
		}
		writeN(t, w, testBuilder(), 20)
		if err := w.Close(context.Background()); err != nil {
			t.Fatalf("Close: %v", err)
		}
		b, _ := store.get("records/ercot/gis_large_gen/dt=2026-08-05/part-0000.jsonl.gz")
		return b
	}
	a, b := run(), run()
	if !bytes.Equal(a, b) {
		t.Error("gzip output is not byte-identical across runs; change detection would see spurious diffs")
	}
	if len(a) == 0 {
		t.Fatal("no bytes written")
	}
}

func TestBatchWriter_roundTripsThroughReadBatch(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	b := testBuilder()
	w, err := records.NewBatchWriter(store, records.BatchConfig{
		Source:    b.Source,
		Dataset:   b.Dataset,
		Partition: b.FetchedAt,
	})
	if err != nil {
		t.Fatalf("NewBatchWriter: %v", err)
	}
	env, err := b.Envelope([]string{"24INR0123"}, time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC),
		map[string]any{"inr": "24INR0123", "mw": -15.5, "cod": ""})
	if err != nil {
		t.Fatalf("Envelope: %v", err)
	}
	ctx := context.Background()
	if err := w.Write(ctx, env); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := w.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw, ok := store.get(w.Keys()[0])
	if !ok {
		t.Fatal("part not stored")
	}
	got, err := records.ReadBatch(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("ReadBatch: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d records, want 1", len(got))
	}
	if got[0].RecordID != env.RecordID || got[0].ContentHash != env.ContentHash {
		t.Error("identity fields did not survive the round trip")
	}
	if !got[0].FetchedAt.Equal(env.FetchedAt) || !got[0].ObservedAt.Equal(env.ObservedAt) {
		t.Error("timestamps did not survive the round trip")
	}
	payload, ok := got[0].Payload.(map[string]any)
	if !ok {
		t.Fatalf("payload type = %T, want map[string]any", got[0].Payload)
	}
	if payload["mw"] != -15.5 {
		t.Errorf("negative capacity did not survive: %v", payload["mw"])
	}
}

func TestBatchWriter_flushIsNoOpWhenEmpty(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	w, err := records.NewBatchWriter(store, records.BatchConfig{Source: "s", Dataset: "d", Partition: testPartition})
	if err != nil {
		t.Fatalf("NewBatchWriter: %v", err)
	}
	ctx := context.Background()
	for range 3 {
		if err := w.Flush(ctx); err != nil {
			t.Fatalf("Flush: %v", err)
		}
	}
	if err := w.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := store.keys(); len(got) != 0 {
		t.Errorf("empty flushes produced objects: %v", got)
	}
}

func TestBatchWriter_closeIsIdempotent(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	w, err := records.NewBatchWriter(store, records.BatchConfig{Source: "s", Dataset: "d", Partition: testPartition})
	if err != nil {
		t.Fatalf("NewBatchWriter: %v", err)
	}
	ctx := context.Background()
	writeN(t, w, testBuilder(), 1)
	if err := w.Close(ctx); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := w.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if got := len(store.keys()); got != 1 {
		t.Errorf("double Close wrote %d objects, want 1", got)
	}
	env, _ := testBuilder().Envelope([]string{"x"}, time.Time{}, struct{}{})
	if err := w.Write(ctx, env); !errors.Is(err, records.ErrClosed) {
		t.Errorf("Write after Close = %v, want ErrClosed", err)
	}
}

func TestBatchWriter_rejectsInvalidEnvelope(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	w, _ := records.NewBatchWriter(store, records.BatchConfig{Source: "s", Dataset: "d", Partition: testPartition})
	err := w.Write(context.Background(), core.Envelope{Source: "s"})
	if !errors.Is(err, records.ErrInvalidEnvelope) {
		t.Errorf("Write(invalid) = %v, want ErrInvalidEnvelope", err)
	}
}

func TestBatchWriter_storeFailurePropagates(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	store.failOn = "part-0000"
	w, _ := records.NewBatchWriter(store, records.BatchConfig{Source: "s", Dataset: "d", Partition: testPartition})
	writeN(t, w, testBuilder(), 1)
	if err := w.Close(context.Background()); err == nil {
		t.Fatal("expected the store error to propagate from Close")
	}
}

func TestNewBatchWriter_rejectsBadConfig(t *testing.T) {
	t.Parallel()
	if _, err := records.NewBatchWriter(nil, records.BatchConfig{Source: "s", Dataset: "d", Partition: testPartition}); err == nil {
		t.Error("expected an error for a nil store")
	}
	if _, err := records.NewBatchWriter(newMemStore(), records.BatchConfig{Dataset: "d", Partition: testPartition}); err == nil {
		t.Error("expected an error for a missing source")
	}
	if _, err := records.NewBatchWriter(newMemStore(), records.BatchConfig{Source: "s", Partition: testPartition}); err == nil {
		t.Error("expected an error for a missing dataset")
	}
	// Partition must be explicit: defaulting to time.Now would split a
	// redelivered job that straddles UTC midnight across two partitions.
	if _, err := records.NewBatchWriter(newMemStore(), records.BatchConfig{Source: "s", Dataset: "d"}); err == nil {
		t.Error("expected an error for a missing partition")
	}
}

func TestBatchWriter_rejectsOversizeRecord(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	w, err := records.NewBatchWriter(store, records.BatchConfig{
		Source: "s", Dataset: "d", Partition: testPartition,
	})
	if err != nil {
		t.Fatalf("NewBatchWriter: %v", err)
	}
	huge := strings.Repeat("x", records.MaxRecordBytes+1)
	env, err := testBuilder().Envelope([]string{"k"}, time.Time{}, map[string]string{"blob": huge})
	if err != nil {
		t.Fatalf("Envelope: %v", err)
	}
	err = w.Write(context.Background(), env)
	if !errors.Is(err, records.ErrRecordTooLarge) {
		t.Fatalf("Write(oversize) = %v, want ErrRecordTooLarge", err)
	}
	// It must fail at write time rather than producing a part ReadBatch cannot
	// decode later.
	if err := w.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := len(store.keys()); got != 0 {
		t.Errorf("an oversize record still produced %d objects", got)
	}
}

func TestBatchWriter_metaCarriesCounts(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	w, _ := records.NewBatchWriter(store, records.BatchConfig{
		Source:    "ercot",
		Dataset:   "gis_large_gen",
		Partition: testPartition,
		Meta:      map[string]string{"run-id": "r-1"},
	})
	writeN(t, w, testBuilder(), 4)
	if err := w.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	key := w.Keys()[0]
	store.mu.Lock()
	meta := store.meta[key]
	store.mu.Unlock()
	if meta["record-count"] != "4" {
		t.Errorf("record-count = %q, want 4", meta["record-count"])
	}
	if meta["run-id"] != "r-1" {
		t.Errorf("caller metadata dropped: %v", meta)
	}
	if meta["content-encoding"] != "gzip" {
		t.Errorf("content-encoding = %q", meta["content-encoding"])
	}
}

func TestReadBatch_rejectsCorruptInput(t *testing.T) {
	t.Parallel()
	if _, err := records.ReadBatch(strings.NewReader("not gzip")); err == nil {
		t.Error("expected an error for non-gzip input")
	}
}

func TestBatchWriter_pendingReportsBufferedRecords(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	w, _ := records.NewBatchWriter(store, records.BatchConfig{Source: "s", Dataset: "d", Partition: testPartition})
	writeN(t, w, testBuilder(), 3)
	if got := w.Pending(); got != 3 {
		t.Errorf("Pending = %d, want 3", got)
	}
	if err := w.Flush(context.Background()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if got := w.Pending(); got != 0 {
		t.Errorf("Pending after Flush = %d, want 0", got)
	}
}

// --- Discriminator: part-key uniqueness across writers sharing a partition ---

// writeRange writes envelopes with natural keys id-lo .. id-(hi-1), so two
// callers using disjoint ranges produce disjoint RecordIDs and the union of a
// partition's records can be checked against the sum of what was written.
func writeRange(t *testing.T, w *records.BatchWriter, b records.Builder, lo, hi int) {
	t.Helper()
	ctx := context.Background()
	for i := lo; i < hi; i++ {
		nk := fmt.Sprintf("24INR%04d", i)
		env, err := b.Envelope([]string{nk}, time.Time{}, map[string]any{"inr": nk, "mw": float64(i)})
		if err != nil {
			t.Fatalf("Envelope %d: %v", i, err)
		}
		if err := w.Write(ctx, env); err != nil {
			t.Fatalf("Write %d: %v", i, err)
		}
	}
}

// readAllRecordIDs decodes every object in the store and returns the RecordIDs
// it actually finds on disk.
//
// Asserting here rather than on BatchWriter.Keys()/Count() is the entire point:
// when two writers collided, both still reported their own keys and counts
// happily, and only the bytes in the store showed that one had erased the
// other.
func readAllRecordIDs(t *testing.T, store *memStore) map[string]bool {
	t.Helper()
	ids := map[string]bool{}
	for _, k := range store.keys() {
		b, ok := store.get(k)
		if !ok {
			t.Fatalf("key %s listed but not readable", k)
		}
		envs, err := records.ReadBatch(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("ReadBatch %s: %v", k, err)
		}
		for _, e := range envs {
			ids[e.RecordID] = true
		}
	}
	return ids
}

// TestBatchWriter_concurrentPartitionWritersDoNotOverwrite is the regression
// test for the silent data loss described in the package doc.
//
// Two parse jobs read two different artifacts — pages 1 and 2 of one paginated
// crawl — and write into the identical (source, dataset, dt=) partition. Before
// the discriminator existed both emitted part-0000.jsonl.gz, the second Put
// overwrote the first, and every return value still reported success: each
// writer's Keys() and Count() described only its own work and neither could see
// the other. So this asserts on the object store, not on return values.
func TestBatchWriter_concurrentPartitionWritersDoNotOverwrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newMemStore()

	const artifactA = "raw/tceq/permitsearch/2026/08/06/page-0001.json"
	const artifactB = "raw/tceq/permitsearch/2026/08/06/page-0002.json"

	cfg := func(artifactKey string) records.BatchConfig {
		return records.BatchConfig{
			Source:        "tceq",
			Dataset:       "permitsearch",
			Partition:     testPartition,
			Discriminator: records.DiscriminatorFromKey(artifactKey),
		}
	}
	b := testBuilder()
	b.Source, b.Dataset = "tceq", "permitsearch"

	wa, err := records.NewBatchWriter(store, cfg(artifactA))
	if err != nil {
		t.Fatalf("NewBatchWriter(A): %v", err)
	}
	wb, err := records.NewBatchWriter(store, cfg(artifactB))
	if err != nil {
		t.Fatalf("NewBatchWriter(B): %v", err)
	}

	// Interleave the two writers, as two Lambda invocations draining one queue
	// would: the loss does not depend on ordering.
	writeRange(t, wa, b, 0, 20)
	writeRange(t, wb, b, 20, 32)
	if err := wa.Close(ctx); err != nil {
		t.Fatalf("Close(A): %v", err)
	}
	if err := wb.Close(ctx); err != nil {
		t.Fatalf("Close(B): %v", err)
	}

	// Both writers' parts must survive as distinct objects.
	keys := store.keys()
	if len(keys) != 2 {
		t.Fatalf("store holds %d objects %v, want 2 — one writer overwrote the other", len(keys), keys)
	}
	if keys[0] == keys[1] {
		t.Fatalf("both writers produced the same key %s", keys[0])
	}
	for _, k := range keys {
		if !strings.HasPrefix(k, "records/tceq/permitsearch/dt=2026-08-05/part-") {
			t.Errorf("key %s left the partition directory", k)
		}
		if !strings.HasSuffix(k, ".jsonl.gz") {
			t.Errorf("key %s lost its extension", k)
		}
	}

	// Keys() feeds core.Result.RecordKeys at every call site and is what
	// downstream tooling consumes, so it must name the same discriminated
	// objects the store actually holds.
	reported := append(wa.Keys(), wb.Keys()...)
	sort.Strings(reported)
	if !slices.Equal(reported, keys) {
		t.Errorf("Keys() = %v, but the store holds %v", reported, keys)
	}

	// The union of what is on disk must equal the sum of what was written.
	got := readAllRecordIDs(t, store)
	if len(got) != 32 {
		t.Fatalf("%d distinct records survived, want 32 (%d written by A + %d by B)",
			len(got), wa.Count(), wb.Count())
	}
	for i := range 32 {
		want := records.RecordID("tceq", "permitsearch", fmt.Sprintf("24INR%04d", i))
		if !got[want] {
			t.Errorf("record 24INR%04d is missing from the store", i)
		}
	}
}

// TestBatchWriter_replayIsByteIdenticalAndSameKeys is the idempotency half of
// the contract: the discriminator must be derived from the artifact, never from
// a counter or the clock, so replaying a job overwrites its own parts in place
// instead of orphaning them under a fresh name.
func TestBatchWriter_replayIsByteIdenticalAndSameKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const artifactKey = "raw/puct/docket/2026/08/06/58245-p1.html"

	run := func() *memStore {
		store := newMemStore()
		w, err := records.NewBatchWriter(store, records.BatchConfig{
			Source:            "puct",
			Dataset:           "docket_filing",
			Partition:         testPartition,
			Discriminator:     records.DiscriminatorFromKey(artifactKey),
			MaxRecordsPerPart: 3, // force several parts, so the counter is exercised too
		})
		if err != nil {
			t.Fatalf("NewBatchWriter: %v", err)
		}
		b := testBuilder()
		b.Source, b.Dataset = "puct", "docket_filing"
		writeRange(t, w, b, 0, 10)
		if err := w.Close(ctx); err != nil {
			t.Fatalf("Close: %v", err)
		}
		return store
	}

	first, second := run(), run()

	k1, k2 := first.keys(), second.keys()
	// Pin the names, not just the count: a counter that reset per part, or a
	// discriminator dropped after part 0, would keep the count at 4.
	disc := records.DiscriminatorFromKey(artifactKey)
	var wantKeys []string
	for i := range 4 {
		wantKeys = append(wantKeys,
			fmt.Sprintf("records/puct/docket_filing/dt=2026-08-05/part-%s-%04d.jsonl.gz", disc, i))
	}
	if !slices.Equal(k1, wantKeys) {
		t.Fatalf("first run wrote\n %v\nwant\n %v", k1, wantKeys)
	}
	if !slices.Equal(k1, k2) {
		t.Fatalf("replay produced a different key set:\n first  = %v\n second = %v", k1, k2)
	}
	for _, k := range k1 {
		b1, _ := first.get(k)
		b2, _ := second.get(k)
		if !bytes.Equal(b1, b2) {
			t.Errorf("replay of %s is not byte-identical (%d vs %d bytes)", k, len(b1), len(b2))
		}
	}

	// A replay writing into a store that already holds the first run must leave
	// exactly the first run's keys — an overwrite in place, with no orphans.
	replayed := run()
	for _, k := range replayed.keys() {
		if _, ok := first.get(k); !ok {
			t.Errorf("replay wrote a key the original run did not: %s", k)
		}
	}
}

func TestDiscriminatorFromKey_isDeterministicAndDistinct(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		key  string
		want string // "" means "expect a non-empty hex value"
	}{
		{name: "empty key yields no discriminator", key: "", want: ""},
		{name: "whitespace-only key yields no discriminator", key: "   \t\n ", want: ""},
		{name: "surrounding whitespace is ignored", key: "  raw/a/b.json  "},
		{name: "typical artifact key", key: "raw/tceq/permitsearch/2026/08/06/page-0001.json"},
		{name: "key with spaces and unicode", key: "raw/x/GIS Report – August.xlsx"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := records.DiscriminatorFromKey(tc.key)
			if tc.want == "" && (tc.key == "" || strings.TrimSpace(tc.key) == "") {
				if got != "" {
					t.Fatalf("DiscriminatorFromKey(%q) = %q, want empty", tc.key, got)
				}
				return
			}
			if len(got) != records.DiscriminatorLen {
				t.Errorf("length = %d, want %d", len(got), records.DiscriminatorLen)
			}
			if !records.ValidDiscriminator(got) {
				t.Errorf("DiscriminatorFromKey produced an invalid discriminator %q", got)
			}
			// Determinism: the same key must hash the same way every time.
			if again := records.DiscriminatorFromKey(tc.key); again != got {
				t.Errorf("not deterministic: %q then %q", got, again)
			}
			// Trimming must not change the value.
			if trimmed := records.DiscriminatorFromKey(strings.TrimSpace(tc.key)); trimmed != got {
				t.Errorf("whitespace changed the discriminator: %q vs %q", got, trimmed)
			}
		})
	}
}

func TestDiscriminatorFromKey_separatesNearIdenticalKeys(t *testing.T) {
	t.Parallel()
	// Real artifact keys differ only in a page number or a date component; the
	// discriminator has to separate exactly those.
	keys := []string{
		"raw/tceq/permitsearch/2026/08/06/page-0001.json",
		"raw/tceq/permitsearch/2026/08/06/page-0002.json",
		"raw/tceq/permitsearch/2026/08/07/page-0001.json",
		"raw/tceq/permitsearch/2026/08/06/page-0001.jsonl",
		"raw/tceq/permitsearch/2026/08/06/Page-0001.json", // case is significant in S3
	}
	seen := map[string]string{}
	for _, k := range keys {
		d := records.DiscriminatorFromKey(k)
		if prev, dup := seen[d]; dup {
			t.Errorf("%q and %q both hash to %s", prev, k, d)
		}
		seen[d] = k
	}
}

func TestBatchWriter_partKeyIncludesDiscriminator(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		disc  string
		index int
		want  string
	}{
		{
			name: "empty discriminator keeps the original layout",
			want: "records/ercot/gis_large_gen/dt=2026-08-05/part-0000.jsonl.gz",
		},
		{
			name:  "empty discriminator still counts up",
			index: 12,
			want:  "records/ercot/gis_large_gen/dt=2026-08-05/part-0012.jsonl.gz",
		},
		{
			name: "discriminator sits between the prefix and the counter",
			disc: "a1b2c3d4e5f6",
			want: "records/ercot/gis_large_gen/dt=2026-08-05/part-a1b2c3d4e5f6-0000.jsonl.gz",
		},
		{
			name:  "discriminator and counter compose",
			disc:  "a1b2c3d4e5f6",
			index: 7,
			want:  "records/ercot/gis_large_gen/dt=2026-08-05/part-a1b2c3d4e5f6-0007.jsonl.gz",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, err := records.NewBatchWriter(newMemStore(), records.BatchConfig{
				Source:        "ercot",
				Dataset:       "gis_large_gen",
				Partition:     testPartition,
				Discriminator: tc.disc,
			})
			if err != nil {
				t.Fatalf("NewBatchWriter: %v", err)
			}
			if got := w.PartKey(tc.index); got != tc.want {
				t.Errorf("PartKey(%d) = %s, want %s", tc.index, got, tc.want)
			}
		})
	}
}

func TestNewBatchWriter_rejectsUnsafeDiscriminator(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		disc string
		ok   bool
	}{
		{name: "empty is allowed", disc: "", ok: true},
		{name: "hex from DiscriminatorFromKey", disc: "0123456789ab", ok: true},
		{name: "hyphen and underscore", disc: "page_1-of-9", ok: true},
		// Upper case is refused: on a case-insensitive volume it would be the
		// same local file as its lower-case twin while being a distinct S3
		// object — the very overwrite the discriminator exists to prevent.
		{name: "upper case collides on a case-insensitive filesystem", disc: "PageA"},
		{name: "mixed case", disc: "0123456789AB"},
		{name: "slash would escape the partition", disc: "a/b"},
		{name: "leading slash would escape the partition", disc: "/abc"},
		{name: "dot-dot would traverse upwards", disc: ".."},
		{name: "dot would forge an extension", disc: "a.jsonl.gz"},
		{name: "space is not filesystem-safe", disc: "a b"},
		{name: "newline is not filesystem-safe", disc: "a\nb"},
		{name: "nul byte", disc: "a\x00b"},
		{name: "non-ascii normalises differently per filesystem", disc: "café"},
		{name: "over the length limit", disc: strings.Repeat("a", records.MaxDiscriminatorLen+1)},
		{name: "exactly at the length limit", disc: strings.Repeat("a", records.MaxDiscriminatorLen), ok: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := records.ValidDiscriminator(tc.disc); got != tc.ok {
				t.Errorf("ValidDiscriminator(%q) = %v, want %v", tc.disc, got, tc.ok)
			}
			_, err := records.NewBatchWriter(newMemStore(), records.BatchConfig{
				Source: "s", Dataset: "d", Partition: testPartition, Discriminator: tc.disc,
			})
			switch {
			case tc.ok && err != nil:
				t.Errorf("NewBatchWriter(%q) = %v, want success", tc.disc, err)
			case !tc.ok && !errors.Is(err, records.ErrInvalidDiscriminator):
				t.Errorf("NewBatchWriter(%q) = %v, want ErrInvalidDiscriminator", tc.disc, err)
			}
		})
	}
}

// TestBatchWriter_discriminatorDoesNotChangeContent guards the migration
// claim: adding a discriminator moves the object but must not alter a single
// byte inside it, so old and new parts stay mutually readable.
func TestBatchWriter_discriminatorDoesNotChangeContent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	body := func(disc string) []byte {
		store := newMemStore()
		w, err := records.NewBatchWriter(store, records.BatchConfig{
			Source: "ercot", Dataset: "gis_large_gen", Partition: testPartition, Discriminator: disc,
		})
		if err != nil {
			t.Fatalf("NewBatchWriter(%q): %v", disc, err)
		}
		writeN(t, w, testBuilder(), 5)
		if err := w.Close(ctx); err != nil {
			t.Fatalf("Close: %v", err)
		}
		b, ok := store.get(w.Keys()[0])
		if !ok {
			t.Fatalf("part not in store")
		}
		return b
	}
	if !bytes.Equal(body(""), body("deadbeef1234")) {
		t.Error("the discriminator changed the part's bytes; it must only change the key")
	}
}

// TestDiscriminatorFromKey_matchesFrozenVectors pins the derivation itself.
//
// Determinism within one process is not the property that matters — the
// property is determinism across releases. If a future edit changed the hash,
// the truncation length or the trimming, every existing part in every partition
// would be orphaned on the next replay and silently double-counted, because the
// replay would write to a new key rather than over the old one. That failure
// would be invisible at runtime, so it is pinned here instead.
//
// Changing these literals is a breaking change to the on-disk data layout and
// requires migrating every object already written.
func TestDiscriminatorFromKey_matchesFrozenVectors(t *testing.T) {
	t.Parallel()
	cases := []struct{ key, want string }{
		{"raw/tceq/permitsearch/2026/08/06/page-0001.json", "29eb4251dcd7"},
		{"raw/ercot/gis_large_gen/2026/08/05/abc123def456-GIS_Report.xlsx", "bdfc766b25bf"},
	}
	for _, tc := range cases {
		got := records.DiscriminatorFromKey(tc.key)
		if got != tc.want {
			t.Errorf("DiscriminatorFromKey(%q) = %q, want %q\n"+
				"If this change was deliberate it breaks the on-disk layout: every\n"+
				"existing part would be orphaned and re-emitted under a new key.",
				tc.key, got, tc.want)
		}
	}
}

// TestBatchWriter_legacyAndDiscriminatedPartsCoexist covers the migration
// state, which is the state the live bucket is actually in: partitions already
// hold undiscriminated part-0000.jsonl.gz objects written before the field
// existed, and new writers add discriminated ones alongside them.
//
// The two forms must occupy distinct keys. If a discriminated writer could ever
// collide with a legacy object the fix would have moved the data loss rather
// than removed it, and the loss would land on precisely the historical records
// nobody is watching.
func TestBatchWriter_legacyAndDiscriminatedPartsCoexist(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newMemStore()

	writers := []string{
		"", // a legacy part already in the partition
		records.DiscriminatorFromKey("raw/s/d/2026/08/05/aaa111-a.json"),
		records.DiscriminatorFromKey("raw/s/d/2026/08/05/bbb222-b.json"),
	}
	for i, disc := range writers {
		w, err := records.NewBatchWriter(store, records.BatchConfig{
			Source: "s", Dataset: "d", Partition: testPartition, Discriminator: disc,
		})
		if err != nil {
			t.Fatalf("NewBatchWriter(%q): %v", disc, err)
		}
		writeRange(t, w, testBuilder(), i*10, i*10+10)
		if err := w.Close(ctx); err != nil {
			t.Fatalf("Close(%q): %v", disc, err)
		}
	}

	keys := store.keys()
	if len(keys) != len(writers) {
		t.Fatalf("store holds %d objects %v, want %d — a discriminated writer collided with the legacy part",
			len(keys), keys, len(writers))
	}
	if !slices.Contains(keys, "records/s/d/dt=2026-08-05/part-0000.jsonl.gz") {
		t.Errorf("the legacy undiscriminated part was displaced: %v", keys)
	}
	if got := len(readAllRecordIDs(t, store)); got != 30 {
		t.Errorf("%d records survived, want 30 across the three writers", got)
	}
}
