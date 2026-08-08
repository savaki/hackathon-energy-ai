package counties_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// testNow is the fixed "now" every test runs at. Nothing here reads wall time.
var testNow = time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)

// fixedClock is a deterministic core.Clock.
type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time                  { return c.t }
func (c fixedClock) Since(t time.Time) time.Duration { return c.t.Sub(t) }

// memStore is an in-memory core.ObjectStore.
type memStore struct {
	mu   sync.Mutex
	objs map[string][]byte
	meta map[string]map[string]string
}

func newMemStore() *memStore {
	return &memStore{objs: map[string][]byte{}, meta: map[string]map[string]string{}}
}

func (m *memStore) Put(_ context.Context, key string, r io.Reader, meta map[string]string) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objs[key] = b
	m.meta[key] = maps.Clone(meta)
	return nil
}

func (m *memStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[key]
	if !ok {
		return nil, fmt.Errorf("memStore: %q not found", key)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *memStore) Meta(_ context.Context, key string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.objs[key]; !ok {
		return nil, fmt.Errorf("memStore: %q not found", key)
	}
	return maps.Clone(m.meta[key]), nil
}

func (m *memStore) Exists(_ context.Context, key string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.objs[key]
	return ok, nil
}

func (m *memStore) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k := range m.objs {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

// keysUnder returns the object keys under a prefix.
func (m *memStore) keysUnder(t *testing.T, prefix string) []string {
	t.Helper()
	keys, err := m.List(context.Background(), prefix)
	if err != nil {
		t.Fatalf("list %s: %v", prefix, err)
	}
	return keys
}

// recordsUnder decodes every envelope written under a prefix.
//
// Assertions about data loss are made HERE, on the object store, never on the
// core.Result a job returned: a Result reports only its own writer's keys, so
// two colliding jobs both report success while one destroys the other.
func (m *memStore) recordsUnder(t *testing.T, prefix string) []core.Envelope {
	t.Helper()
	var out []core.Envelope
	for _, k := range m.keysUnder(t, prefix) {
		m.mu.Lock()
		b := m.objs[k]
		m.mu.Unlock()
		envs, err := records.ReadBatch(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("read batch %s: %v", k, err)
		}
		out = append(out, envs...)
	}
	return out
}

// snapshot returns every object under a prefix, key to bytes.
func (m *memStore) snapshot(t *testing.T, prefix string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, k := range m.keysUnder(t, prefix) {
		m.mu.Lock()
		out[k] = bytes.Clone(m.objs[k])
		m.mu.Unlock()
	}
	return out
}

// memState is an in-memory core.StateStore. Only the checkpoint methods carry
// behaviour; the rest satisfy the interface.
type memState struct {
	mu          sync.Mutex
	checkpoints map[string][]byte
	seen        map[string]bool
}

func newMemState() *memState {
	return &memState{checkpoints: map[string][]byte{}, seen: map[string]bool{}}
}

func (s *memState) GetValidator(context.Context, string) (core.Validator, bool, error) {
	return core.Validator{}, false, nil
}
func (s *memState) PutValidator(context.Context, string, core.Validator) error { return nil }
func (s *memState) Seen(_ context.Context, key string, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen[key] {
		return true, nil
	}
	s.seen[key] = true
	return false, nil
}
func (s *memState) Unsee(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.seen, key)
	return nil
}
func (s *memState) GetCheckpoint(_ context.Context, source string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkpoints[source], nil
}
func (s *memState) PutCheckpoint(_ context.Context, source string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkpoints[source] = bytes.Clone(data)
	return nil
}

// checkpoint returns the stored raw checkpoint for a key.
func (s *memState) checkpoint(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.checkpoints[key])
}

// capturingLogger records log lines so a test can assert a warning was raised.
type capturingLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *capturingLogger) log(level, msg string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, level+" "+msg+" "+fmt.Sprint(args...))
}

func (l *capturingLogger) Debug(msg string, args ...any) { l.log("DEBUG", msg, args...) }
func (l *capturingLogger) Info(msg string, args ...any)  { l.log("INFO", msg, args...) }
func (l *capturingLogger) Warn(msg string, args ...any)  { l.log("WARN", msg, args...) }
func (l *capturingLogger) Error(msg string, args ...any) { l.log("ERROR", msg, args...) }
func (l *capturingLogger) With(...any) core.Logger       { return l }

// testDeps wires a full core.Deps against an httptest server.
//
// The real fetch.Client is used rather than a stub so the crawler is exercised
// through the same politeness and error-classification path it uses in
// production. Robots enforcement is disabled because the httptest server is
// ours; rate limits are raised so the suite never sleeps.
func testDeps(store *memStore, state *memState) core.Deps {
	if store == nil {
		store = newMemStore()
	}
	if state == nil {
		state = newMemState()
	}
	clk := fixedClock{t: testNow}
	return core.Deps{
		HTTP: fetch.New(fetch.Config{
			DisableRobots: true,
			DefaultRate:   fetch.HostRate{RequestsPerSecond: 10000, Burst: 1000},
			Clock:         clk,
			MaxAttempts:   1,
		}),
		Store: store,
		State: state,
		Clock: clk,
		Log:   &capturingLogger{},
	}
}

// fixture reads a testdata file.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

// remarshal round-trips a payload through JSON into dst. Envelopes read back
// from a batch carry their payload as a map; a test that wants the typed
// struct has to convert.
func remarshal(t *testing.T, src any, dst any) {
	t.Helper()
	b, err := json.Marshal(src)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
}

// runToCompletion drains a job graph in-process, returning every result in
// execution order. It is the local runner in miniature and is what makes a
// discover→fetch→parse assertion possible without the CLI.
func runToCompletion(t *testing.T, c core.Crawler, deps core.Deps, seed core.Job, maxJobs int) []core.Result {
	t.Helper()
	queue := []core.Job{seed}
	var out []core.Result
	for len(queue) > 0 {
		if len(out) >= maxJobs {
			t.Fatalf("job graph did not terminate within %d jobs — a fan-out is looping", maxJobs)
		}
		job := queue[0]
		queue = queue[1:]
		res, err := c.Handle(context.Background(), job, deps)
		if err != nil {
			t.Fatalf("%s %s %v: %v", job.Source, job.Kind, job.Params, err)
		}
		out = append(out, res)
		queue = append(queue, res.NextJobs...)
	}
	return out
}

// compile-time checks that the doubles satisfy the contracts.
var (
	_ core.ObjectStore = (*memStore)(nil)
	_ core.StateStore  = (*memState)(nil)
	_ core.Clock       = fixedClock{}
	_ core.Logger      = (*capturingLogger)(nil)
)
