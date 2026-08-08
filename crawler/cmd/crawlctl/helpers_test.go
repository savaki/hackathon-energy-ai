package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"
	queuelocal "github.com/matt/energy-crawler/internal/queue/local"
	"github.com/matt/energy-crawler/internal/registry"
)

// fakeCrawler is a core.Crawler whose behaviour a test controls. It does NOT
// implement all.RobotsReporter, so it stands for the ordinary unrestricted
// source.
type fakeCrawler struct {
	name   string
	seeds  []core.Job
	handle func(ctx context.Context, job core.Job) (core.Result, error)

	mu    sync.Mutex
	calls []core.Job
}

func (f *fakeCrawler) Name() string { return f.name }

func (f *fakeCrawler) Seeds() []core.Job {
	if f.seeds != nil {
		return f.seeds
	}
	return []core.Job{{ID: f.name + "-seed", Source: f.name, Kind: core.KindDiscover}}
}

func (f *fakeCrawler) Handle(ctx context.Context, job core.Job, _ core.Deps) (core.Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, job)
	f.mu.Unlock()
	if f.handle == nil {
		return core.Result{}, nil
	}
	return f.handle(ctx, job)
}

// handled returns the jobs this crawler was asked to run.
func (f *fakeCrawler) handled() []core.Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]core.Job(nil), f.calls...)
}

// restrictedCrawler is a fakeCrawler that declares a robots restriction, which
// is what the exclusion logic keys off.
type restrictedCrawler struct{ *fakeCrawler }

func (restrictedCrawler) RobotsRestricted() bool { return true }

// newTestQueue opens a local queue spool in a temporary directory.
func newTestQueue(t *testing.T, opts queuelocal.Options) *queuelocal.Queue {
	t.Helper()
	if opts.Root == "" {
		opts.Root = filepath.Join(t.TempDir(), "queue")
	}
	if opts.Clock == nil {
		opts.Clock = clock.Real()
	}
	q, err := queuelocal.New(opts)
	if err != nil {
		t.Fatalf("open test queue: %v", err)
	}
	t.Cleanup(func() { _ = q.Close() })
	return q
}

// newTestRegistry registers crawlers into a fresh registry.
func newTestRegistry(t *testing.T, crawlers ...core.Crawler) *registry.Registry {
	t.Helper()
	reg := registry.New()
	for _, c := range crawlers {
		reg.Register(c)
	}
	return reg
}

// enqueueJobs puts n jobs for source into q.
func enqueueJobs(t *testing.T, q *queuelocal.Queue, source string, kind core.JobKind, n int) []core.Job {
	t.Helper()
	jobs := make([]core.Job, n)
	for i := range n {
		jobs[i] = core.Job{
			Source: source,
			Kind:   kind,
			Params: map[string]string{"n": string(rune('a'+i%26)) + strings.Repeat("x", i/26)},
		}
		jobs[i].ID = queuelocal.DeriveID(jobs[i])
	}
	if err := q.Enqueue(context.Background(), jobs); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	return jobs
}

// allowAll builds a selection that includes every named source, bypassing the
// robots policy, for tests that are about the pool rather than the policy.
func allowAll(t *testing.T, reg core.Registry) selection {
	t.Helper()
	sel, err := selectSources(reg, sourceSelection{})
	if err != nil {
		t.Fatalf("selectSources: %v", err)
	}
	return sel
}

// runCLI drives dispatch with captured output and a controlled environment.
func runCLI(t *testing.T, envVars map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = dispatch(context.Background(), env{
		args:   args,
		stdout: &out,
		stderr: &errOut,
		getenv: func(k string) string { return envVars[k] },
	})
	return code, out.String(), errOut.String()
}

// localDirs returns the global flags pointing every store at a temp directory,
// so a test never touches the working tree.
func localDirs(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	return []string{
		"--data-dir=" + filepath.Join(dir, "data"),
		"--queue-dir=" + filepath.Join(dir, "var", "queue"),
		"--state-db=" + filepath.Join(dir, "var", "state.db"),
		"--drop-dir=" + filepath.Join(dir, "drop", "ercot"),
	}
}
