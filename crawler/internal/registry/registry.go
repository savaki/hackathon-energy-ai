// Package registry implements core.Registry: the name -> Crawler lookup that
// both the local CLI and the Lambda handler dispatch through.
//
// Registration happens in package init functions, so a duplicate name is a
// programming error that exists before any work is done. This package panics on
// it rather than silently overwriting: a silently shadowed crawler would look
// like a source that simply stopped producing data, which is exactly the kind
// of failure this system is supposed to make impossible to miss.
package registry

import (
	"fmt"
	"slices"
	"sync"

	"github.com/matt/energy-crawler/internal/core"
)

// Registry is a concurrent-safe implementation of core.Registry. The zero value
// is ready to use.
type Registry struct {
	mu       sync.RWMutex
	crawlers map[string]core.Crawler
}

// New returns an empty Registry.
func New() *Registry { return &Registry{} }

// Register adds c under c.Name().
//
// It panics if c is nil, if c.Name() is empty, or if the name is already
// registered. All three are programming errors detectable at init time, and a
// panic there fails the process at startup instead of producing a half-wired
// crawler fleet at runtime.
//
// A typed-nil crawler (a nil *T stored in a core.Crawler) is not nil to the
// runtime and will instead fault inside c.Name(); that is still a startup
// panic, which is the point.
func (r *Registry) Register(c core.Crawler) {
	if c == nil {
		panic("registry: Register called with a nil Crawler")
	}
	name := c.Name()
	if name == "" {
		panic(fmt.Sprintf("registry: Crawler %T returned an empty Name()", c))
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, dup := r.crawlers[name]; dup {
		panic(fmt.Sprintf("registry: duplicate crawler name %q (already registered by %T, now %T)", name, existing, c))
	}
	if r.crawlers == nil {
		r.crawlers = make(map[string]core.Crawler)
	}
	r.crawlers[name] = c
}

// Get returns the crawler registered under name, and whether it was found.
func (r *Registry) Get(name string) (core.Crawler, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.crawlers[name]
	return c, ok
}

// Names returns every registered name in lexical order. The ordering is
// guaranteed so that CLI output and run manifests are stable across runs.
func (r *Registry) Names() []string {
	r.mu.RLock()
	names := make([]string, 0, len(r.crawlers))
	for name := range r.crawlers {
		names = append(names, name)
	}
	r.mu.RUnlock()

	slices.Sort(names)
	return names
}

// AllSeeds returns the seed jobs of every registered crawler, grouped by
// crawler in Names() order so a full seed run is reproducible.
//
// A crawler that returns no seeds contributes nothing; the result is never nil
// but may be empty.
func (r *Registry) AllSeeds() []core.Job {
	r.mu.RLock()
	crawlers := make([]core.Crawler, 0, len(r.crawlers))
	names := make([]string, 0, len(r.crawlers))
	for name := range r.crawlers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		crawlers = append(crawlers, r.crawlers[name])
	}
	r.mu.RUnlock()

	// Seeds() is called outside the lock: it is crawler-supplied code and must
	// not be able to deadlock the registry by registering from within it.
	seeds := make([]core.Job, 0, len(crawlers))
	for _, c := range crawlers {
		seeds = append(seeds, c.Seeds()...)
	}
	return seeds
}

// Len returns the number of registered crawlers.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.crawlers)
}

// defaultRegistry is the process-wide registry that source packages register
// into from their init functions.
var defaultRegistry = New()

// Default returns the process-wide Registry used by the package-level
// functions. Source packages register into it from init; the CLI and the Lambda
// handler resolve through it.
func Default() *Registry { return defaultRegistry }

// Register adds c to the default Registry. Intended for use from a source
// package's init function:
//
//	func init() { registry.Register(&Crawler{}) }
func Register(c core.Crawler) { defaultRegistry.Register(c) }

// Get returns the crawler registered under name in the default Registry.
func Get(name string) (core.Crawler, bool) { return defaultRegistry.Get(name) }

// Names returns the sorted names registered in the default Registry.
func Names() []string { return defaultRegistry.Names() }

// AllSeeds returns the seed jobs of every crawler in the default Registry.
func AllSeeds() []core.Job { return defaultRegistry.AllSeeds() }

// Compile-time proof that the implementation satisfies the contract.
var _ core.Registry = (*Registry)(nil)
