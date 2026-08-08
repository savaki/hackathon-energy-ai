package tceq_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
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

func (c *fixedClock) Since(t time.Time) time.Duration {
	return c.Now().Sub(t)
}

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
	// putErr, when set, fails every Put.
	putErr error
}

func newMemStore() *memStore {
	return &memStore{objs: map[string][]byte{}, meta: map[string]map[string]string{}}
}

func (m *memStore) Put(_ context.Context, key string, r io.Reader, meta map[string]string) error {
	if m.putErr != nil {
		return m.putErr
	}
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

// recordsUnder decodes every envelope written under a dataset prefix.
func (m *memStore) recordsUnder(t *testing.T, prefix string) []core.Envelope {
	t.Helper()
	keys, err := m.List(context.Background(), prefix)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var out []core.Envelope
	for _, k := range keys {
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

// testDeps builds a core.Deps wired to in-memory fakes and a real fetch.Client
// with robots enforcement disabled — an httptest server serves no robots.txt,
// and the fetch layer's own robots behaviour has its own test suite. The
// crawler's robots *policy* is asserted separately in
// TestNSRCrawler_fetchWithoutOverride_refusesOnRobots.
func testDeps(t *testing.T, store *memStore) core.Deps {
	t.Helper()
	if store == nil {
		store = newMemStore()
	}
	clk := newClock(testTime)
	return core.Deps{
		HTTP: fetch.New(fetch.Config{
			DisableRobots: true,
			Clock:         clk,
			DefaultRate:   fetch.HostRate{RequestsPerSecond: 1000, Burst: 1000},
			MaxAttempts:   1,
		}),
		Store: store,
		Clock: clk,
		Log:   &capturingLogger{},
	}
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
