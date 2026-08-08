package conferences_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// fixedClock is a controllable core.Clock. Nothing in these tests sleeps or
// reads wall time.
type fixedClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock(t time.Time) *fixedClock { return &fixedClock{t: t} }

func (c *fixedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fixedClock) Since(t time.Time) time.Duration { return c.Now().Sub(t) }

// Advance moves the clock forward.
func (c *fixedClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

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
	if meta == nil {
		m.meta[key] = nil
	} else {
		m.meta[key] = maps.Clone(meta)
	}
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
// Assertions about data loss must be made HERE, on the object store, never on
// the core.Result a job returned: a Result reports only its own writer's keys
// and count, so two colliding jobs both report success while one destroys the
// other. That blindness is exactly how the part-key collision bug survived 164
// tests.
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

// contains reports whether any logged line contains sub.
func (l *capturingLogger) contains(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			return true
		}
	}
	return false
}

// testTime is the fixed "now" every test runs at.
var testTime = time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC)

// forbiddenHTTP fails the test if any request is made through it.
//
// It is how "refuses before any request is made" is asserted as a fact rather
// than as an intention: a crawler that built a request and then discarded the
// response would pass a test that only checked the error.
type forbiddenHTTP struct {
	t *testing.T
}

func (f forbiddenHTTP) Do(_ context.Context, req core.Request) (*core.Response, error) {
	f.t.Helper()
	f.t.Fatalf("an HTTP request was made to %s, but this crawler must refuse before contacting the host", req.URL)
	return nil, nil
}

// testEnv bundles a core.Deps with handles on the fakes behind it, so a test
// can advance the clock or read the log without a second constructor.
type testEnv struct {
	Deps  core.Deps
	Store *memStore
	Clock *fixedClock
	Log   *capturingLogger
}

// testDeps builds a core.Deps wired to in-memory fakes and a real fetch.Client
// with robots enforcement disabled — an httptest server serves no robots.txt,
// and the fetch layer's own robots behaviour has its own suite. Each crawler's
// robots *policy* is asserted separately.
func testDeps(t *testing.T, store *memStore) testEnv {
	t.Helper()
	if store == nil {
		store = newMemStore()
	}
	clk := newClock(testTime)
	log := &capturingLogger{}
	return testEnv{
		Deps: core.Deps{
			HTTP: fetch.New(fetch.Config{
				DisableRobots: true,
				Clock:         clk,
				DefaultRate:   fetch.HostRate{RequestsPerSecond: 1000, Burst: 1000},
				MaxAttempts:   1,
			}),
			Store: store,
			Clock: clk,
			Log:   log,
		},
		Store: store,
		Clock: clk,
		Log:   log,
	}
}

// objectBytes returns a stored object's exact bytes.
func (m *memStore) objectBytes(t *testing.T, key string) []byte {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[key]
	if !ok {
		t.Fatalf("memStore: %q not found", key)
	}
	return bytes.Clone(b)
}

// snapshot returns every object under a prefix, key to bytes.
func (m *memStore) snapshot(t *testing.T, prefix string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, k := range m.keysUnder(t, prefix) {
		out[k] = m.objectBytes(t, k)
	}
	return out
}

// fixture reads a testdata file.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

// remarshal round-trips a payload through JSON into dst. Envelopes read back
// from a batch carry their payload as a map, so a test that wants the typed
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
