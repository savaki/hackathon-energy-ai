package municipal_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// testTime is the fixed "now" every test runs at.
var testTime = time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)

// memStore is an in-memory core.ObjectStore. Tests must not depend on
// internal/store, so this is deliberately a local double.
type memStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	meta    map[string]map[string]string
}

func newStore() *memStore {
	return &memStore{objects: map[string][]byte{}, meta: map[string]map[string]string{}}
}

func (m *memStore) Put(_ context.Context, key string, r io.Reader, meta map[string]string) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = b
	m.meta[key] = meta
	return nil
}

func (m *memStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[key]
	if !ok {
		return nil, fmt.Errorf("memstore: %s: %w", key, os.ErrNotExist)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *memStore) Meta(_ context.Context, key string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.objects[key]; !ok {
		return nil, fmt.Errorf("memstore: %s: %w", key, os.ErrNotExist)
	}
	return m.meta[key], nil
}

func (m *memStore) Exists(_ context.Context, key string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.objects[key]
	return ok, nil
}

func (m *memStore) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k := range m.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

// recordsUnder decodes every envelope written under a key prefix, in key
// order.
func (m *memStore) recordsUnder(t *testing.T, prefix string) []core.Envelope {
	t.Helper()
	keys, err := m.List(context.Background(), prefix)
	if err != nil {
		t.Fatalf("list %s: %v", prefix, err)
	}
	var out []core.Envelope
	for _, k := range keys {
		m.mu.Lock()
		b := m.objects[k]
		m.mu.Unlock()
		envs, err := records.ReadBatch(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("read batch %s: %v", k, err)
		}
		out = append(out, envs...)
	}
	return out
}

// stubHTTP is a scripted core.HTTPClient keyed by URL. A URL with no entry
// answers 404, which is what an unscripted page should look like.
type stubHTTP struct {
	mu        sync.Mutex
	responses map[string]*core.Response
	errs      map[string]error
	calls     []core.Request
}

func newHTTP() *stubHTTP {
	return &stubHTTP{responses: map[string]*core.Response{}, errs: map[string]error{}}
}

func (s *stubHTTP) Do(_ context.Context, req core.Request) (*core.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, req)
	if err, ok := s.errs[req.URL]; ok {
		return nil, err
	}
	if r, ok := s.responses[req.URL]; ok {
		clone := *r
		if clone.FinalURL == "" {
			clone.FinalURL = req.URL
		}
		if clone.FetchedAt.IsZero() {
			clone.FetchedAt = testTime
		}
		return &clone, nil
	}
	return &core.Response{StatusCode: 404, FinalURL: req.URL, Headers: map[string]string{}}, nil
}

// serve scripts a 200 response for a URL.
func (s *stubHTTP) serve(url string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.responses[url] = &core.Response{StatusCode: 200, Body: body}
}

func (s *stubHTTP) lastRequest() core.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		return core.Request{}
	}
	return s.calls[len(s.calls)-1]
}

// memState is an in-memory core.StateStore. Only the checkpoint half is
// exercised here; the validator and dedupe halves belong to internal/fetch.
type memState struct {
	mu          sync.Mutex
	checkpoints map[string][]byte
	puts        int
}

func newState() *memState { return &memState{checkpoints: map[string][]byte{}} }

func (s *memState) GetValidator(context.Context, string) (core.Validator, bool, error) {
	return core.Validator{}, false, nil
}
func (s *memState) PutValidator(context.Context, string, core.Validator) error { return nil }
func (s *memState) Seen(context.Context, string, time.Duration) (bool, error)  { return false, nil }
func (s *memState) Unsee(context.Context, string) error                        { return nil }

func (s *memState) GetCheckpoint(_ context.Context, source string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkpoints[source], nil
}

func (s *memState) PutCheckpoint(_ context.Context, source string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts++
	s.checkpoints[source] = append([]byte(nil), data...)
	return nil
}

// fixedClock is a deterministic core.Clock.
type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time                  { return c.t }
func (c fixedClock) Since(t time.Time) time.Duration { return c.t.Sub(t) }

// testLogger records log lines so a test can assert that a warning was
// emitted rather than swallowed.
type testLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *testLogger) log(level, msg string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, level+" "+msg+" "+fmt.Sprint(args...))
}
func (l *testLogger) Debug(msg string, args ...any) { l.log("DEBUG", msg, args...) }
func (l *testLogger) Info(msg string, args ...any)  { l.log("INFO", msg, args...) }
func (l *testLogger) Warn(msg string, args ...any)  { l.log("WARN", msg, args...) }
func (l *testLogger) Error(msg string, args ...any) { l.log("ERROR", msg, args...) }
func (l *testLogger) With(...any) core.Logger       { return l }

func (l *testLogger) contains(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// newDeps assembles a fully offline core.Deps.
func newDeps() (core.Deps, *memStore, *stubHTTP, *memState, *testLogger) {
	st, ht, stt, lg := newStore(), newHTTP(), newState(), &testLogger{}
	return core.Deps{
		HTTP:  ht,
		Store: st,
		State: stt,
		Clock: fixedClock{t: testTime},
		Log:   lg,
	}, st, ht, stt, lg
}

// readFixture loads a testdata file, failing the test if it is missing.
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("reading fixture %s: %v", name, err)
	}
	return b
}
