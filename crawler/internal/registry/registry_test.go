package registry_test

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/registry"
)

// stubCrawler is a minimal core.Crawler for registry tests.
type stubCrawler struct {
	name  string
	seeds []core.Job
}

func (s stubCrawler) Name() string { return s.name }

func (s stubCrawler) Handle(context.Context, core.Job, core.Deps) (core.Result, error) {
	return core.Result{}, nil
}

func (s stubCrawler) Seeds() []core.Job { return s.seeds }

func seed(source string) core.Job {
	return core.Job{ID: source + ":discover", Source: source, Kind: core.KindDiscover}
}

func TestRegistry_RegisterAndGet(t *testing.T) {
	t.Parallel()

	r := registry.New()
	c := stubCrawler{name: "ercot.gis"}
	r.Register(c)

	got, ok := r.Get("ercot.gis")
	if !ok {
		t.Fatal("Get(ercot.gis) reported not found after Register")
	}
	if got.Name() != "ercot.gis" {
		t.Fatalf("Get returned crawler %q, want ercot.gis", got.Name())
	}
	if n := r.Len(); n != 1 {
		t.Fatalf("Len() = %d, want 1", n)
	}
}

func TestRegistry_Get_unknownNameReportsNotFound(t *testing.T) {
	t.Parallel()

	r := registry.New()
	r.Register(stubCrawler{name: "ercot.gis"})

	if c, ok := r.Get("puct.filings"); ok {
		t.Fatalf("Get(puct.filings) = %v, true; want not found", c)
	}
}

func TestRegistry_zeroValueIsUsable(t *testing.T) {
	t.Parallel()

	var r registry.Registry
	if got := r.Names(); len(got) != 0 {
		t.Fatalf("Names() on zero value = %v, want empty", got)
	}
	if got := r.AllSeeds(); len(got) != 0 {
		t.Fatalf("AllSeeds() on zero value = %v, want empty", got)
	}
	r.Register(stubCrawler{name: "a"})
	if _, ok := r.Get("a"); !ok {
		t.Fatal("Register on zero value did not take effect")
	}
}

func TestRegistry_Register_panicsOnProgrammingErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		setup      func(*registry.Registry)
		register   core.Crawler
		wantSubstr string
	}{
		{
			name:       "duplicate name",
			setup:      func(r *registry.Registry) { r.Register(stubCrawler{name: "ercot.gis"}) },
			register:   stubCrawler{name: "ercot.gis"},
			wantSubstr: `duplicate crawler name "ercot.gis"`,
		},
		{
			name:       "empty name",
			setup:      func(*registry.Registry) {},
			register:   stubCrawler{name: ""},
			wantSubstr: "empty Name()",
		},
		{
			name:       "nil crawler",
			setup:      func(*registry.Registry) {},
			register:   nil,
			wantSubstr: "nil Crawler",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := registry.New()
			tc.setup(r)

			defer func() {
				got := recover()
				if got == nil {
					t.Fatalf("Register did not panic; want panic containing %q", tc.wantSubstr)
				}
				msg, ok := got.(string)
				if !ok {
					t.Fatalf("panic value %#v is not a string", got)
				}
				if !strings.Contains(msg, tc.wantSubstr) {
					t.Fatalf("panic = %q, want it to contain %q", msg, tc.wantSubstr)
				}
			}()
			r.Register(tc.register)
		})
	}
}

// A duplicate registration must not replace the crawler that got there first;
// the panic is the contract, silent shadowing is the bug being prevented.
func TestRegistry_Register_duplicateDoesNotOverwrite(t *testing.T) {
	t.Parallel()

	r := registry.New()
	first := stubCrawler{name: "dup", seeds: []core.Job{seed("first")}}
	r.Register(first)

	func() {
		defer func() { _ = recover() }()
		r.Register(stubCrawler{name: "dup", seeds: []core.Job{seed("second")}})
	}()

	got, _ := r.Get("dup")
	if diff := cmp.Diff(first.Seeds(), got.Seeds()); diff != "" {
		t.Fatalf("registered crawler was replaced (-want +got):\n%s", diff)
	}
	if n := r.Len(); n != 1 {
		t.Fatalf("Len() = %d, want 1", n)
	}
}

func TestRegistry_Names_isSortedRegardlessOfRegistrationOrder(t *testing.T) {
	t.Parallel()

	r := registry.New()
	for _, n := range []string{"tceq.permits", "ercot.gis", "puct.filings", "eia.860"} {
		r.Register(stubCrawler{name: n})
	}

	want := []string{"eia.860", "ercot.gis", "puct.filings", "tceq.permits"}
	if diff := cmp.Diff(want, r.Names()); diff != "" {
		t.Fatalf("Names() mismatch (-want +got):\n%s", diff)
	}
}

func TestRegistry_AllSeeds_isGroupedByNameOrder(t *testing.T) {
	t.Parallel()

	r := registry.New()
	r.Register(stubCrawler{name: "zeta", seeds: []core.Job{seed("zeta")}})
	r.Register(stubCrawler{name: "alpha", seeds: []core.Job{seed("alpha-1"), seed("alpha-2")}})
	r.Register(stubCrawler{name: "mid"}) // contributes nothing

	want := []core.Job{seed("alpha-1"), seed("alpha-2"), seed("zeta")}
	if diff := cmp.Diff(want, r.AllSeeds()); diff != "" {
		t.Fatalf("AllSeeds() mismatch (-want +got):\n%s", diff)
	}
}

func TestRegistry_AllSeeds_emptyRegistryReturnsEmptyNotNil(t *testing.T) {
	t.Parallel()

	got := registry.New().AllSeeds()
	if got == nil {
		t.Fatal("AllSeeds() = nil, want an empty slice")
	}
	if len(got) != 0 {
		t.Fatalf("AllSeeds() = %v, want empty", got)
	}
}

// AllSeeds calls crawler-supplied code; doing so under the lock would deadlock
// if that code touched the registry. Registering from Seeds() is pathological
// but it is exactly the shape that would hang in production.
func TestRegistry_AllSeeds_crawlerMayTouchRegistryWithoutDeadlock(t *testing.T) {
	t.Parallel()

	r := registry.New()
	r.Register(reentrantCrawler{r: r})

	done := make(chan []core.Job, 1)
	go func() { done <- r.AllSeeds() }()

	// The timer only fires on failure, so a passing run never waits on it.
	select {
	case got := <-done:
		if len(got) != 1 {
			t.Fatalf("AllSeeds() = %v, want 1 job", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("AllSeeds deadlocked while a crawler read the registry from Seeds()")
	}
}

type reentrantCrawler struct{ r *registry.Registry }

func (reentrantCrawler) Name() string { return "reentrant" }

func (reentrantCrawler) Handle(context.Context, core.Job, core.Deps) (core.Result, error) {
	return core.Result{}, nil
}

func (c reentrantCrawler) Seeds() []core.Job {
	c.r.Names() // takes the read lock again
	return []core.Job{seed("reentrant")}
}

func TestRegistry_concurrentRegisterGetAndNames_areRaceFree(t *testing.T) {
	t.Parallel()

	r := registry.New()
	const n = 64

	var wg sync.WaitGroup
	wg.Add(n * 2)
	for i := range n {
		go func() {
			defer wg.Done()
			r.Register(stubCrawler{name: string(rune('a'+i%26)) + "." + strconv.Itoa(i), seeds: []core.Job{seed("s")}})
		}()
		go func() {
			defer wg.Done()
			r.Names()
			r.Get("nope")
			r.AllSeeds()
		}()
	}
	wg.Wait()

	if got := r.Len(); got != n {
		t.Fatalf("Len() = %d, want %d", got, n)
	}
	if got := len(r.Names()); got != n {
		t.Fatalf("len(Names()) = %d, want %d", got, n)
	}
}

func TestDefault_packageLevelFunctionsShareOneRegistry(t *testing.T) {
	// Not parallel: mutates process-wide state.
	registry.Register(stubCrawler{name: "test.default", seeds: []core.Job{seed("test.default")}})

	if _, ok := registry.Get("test.default"); !ok {
		t.Fatal("Get did not see a crawler registered via the package-level Register")
	}
	if _, ok := registry.Default().Get("test.default"); !ok {
		t.Fatal("Default() is not the registry backing the package-level functions")
	}

	var found bool
	for _, n := range registry.Names() {
		if n == "test.default" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Names() = %v, want it to contain test.default", registry.Names())
	}

	var seeded bool
	for _, j := range registry.AllSeeds() {
		if j.Source == "test.default" {
			seeded = true
		}
	}
	if !seeded {
		t.Fatal("AllSeeds() did not include the default registry's seeds")
	}
}
