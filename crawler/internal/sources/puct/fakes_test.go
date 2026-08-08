package puct_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
)

// memStore is an in-memory core.ObjectStore.
type memStore struct {
	mu   sync.Mutex
	objs map[string][]byte
	meta map[string]map[string]string
	// putErr, when set, fails every Put. Used to prove a write failure does
	// not advance the checkpoint.
	putErr error
}

func newMemStore() *memStore {
	return &memStore{objs: map[string][]byte{}, meta: map[string]map[string]string{}}
}

func (m *memStore) Put(_ context.Context, key string, r io.Reader, meta map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.putErr != nil {
		return m.putErr
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.objs[key] = b
	if meta == nil {
		delete(m.meta, key)
	} else {
		cp := make(map[string]string, len(meta))
		for k, v := range meta {
			cp[k] = v
		}
		m.meta[key] = cp
	}
	return nil
}

func (m *memStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[key]
	if !ok {
		return nil, fmt.Errorf("memstore: %s: %w", key, os.ErrNotExist)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *memStore) Meta(_ context.Context, key string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.objs[key]; !ok {
		return nil, fmt.Errorf("memstore: %s: %w", key, os.ErrNotExist)
	}
	return m.meta[key], nil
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

func (m *memStore) keys() []string {
	out, _ := m.List(context.Background(), "")
	return out
}

func (m *memStore) get(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[key]
	return b, ok
}

// memState is an in-memory core.StateStore. Only the checkpoint methods carry
// behaviour; the rest satisfy the interface.
type memState struct {
	mu          sync.Mutex
	checkpoints map[string][]byte
	validators  map[string]core.Validator
	seen        map[string]bool
	getErr      error
}

func newMemState() *memState {
	return &memState{
		checkpoints: map[string][]byte{},
		validators:  map[string]core.Validator{},
		seen:        map[string]bool{},
	}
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
	if s.getErr != nil {
		return nil, s.getErr
	}
	return s.checkpoints[source], nil
}

func (s *memState) PutCheckpoint(_ context.Context, source string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkpoints[source] = append([]byte(nil), data...)
	return nil
}

func (s *memState) checkpoint(source string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.checkpoints[source])
}

// fixedClock is a deterministic core.Clock. No test in this package reads the
// wall clock.
type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time                  { return c.t }
func (c fixedClock) Since(t time.Time) time.Duration { return c.t.Sub(t) }

// testNow is the instant every test runs at.
var testNow = time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC)

// nopLogger discards structured log output.
type nopLogger struct{}

func (nopLogger) Debug(string, ...any)      {}
func (nopLogger) Info(string, ...any)       {}
func (nopLogger) Warn(string, ...any)       {}
func (nopLogger) Error(string, ...any)      {}
func (l nopLogger) With(...any) core.Logger { return l }

// testDeps wires a full core.Deps against an httptest server.
//
// The real fetch.Client is used rather than a stub so that the crawlers are
// exercised through the same politeness, redirect and error-classification
// path they use in production. Robots enforcement is disabled because the
// httptest server is ours; rate limits are raised so the suite does not sleep.
func testDeps(t *testing.T, store *memStore, state *memState) core.Deps {
	t.Helper()
	if store == nil {
		store = newMemStore()
	}
	if state == nil {
		state = newMemState()
	}
	return core.Deps{
		HTTP: fetch.New(fetch.Config{
			DisableRobots: true,
			DefaultRate:   fetch.HostRate{RequestsPerSecond: 10000, Burst: 1000},
			Clock:         fixedClock{t: testNow},
		}),
		Store: store,
		State: state,
		Clock: fixedClock{t: testNow},
		Log:   nopLogger{},
	}
}

// fixture reads a testdata file.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("reading fixture %s: %v", name, err)
	}
	return b
}

// compile-time checks that the doubles satisfy the contract.
var (
	_ core.ObjectStore = (*memStore)(nil)
	_ core.StateStore  = (*memState)(nil)
	_ core.Clock       = fixedClock{}
	_ core.Logger      = nopLogger{}
)

// jsonUnmarshal is a thin wrapper so tests can decode a checkpoint without
// importing encoding/json in every file.
func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
