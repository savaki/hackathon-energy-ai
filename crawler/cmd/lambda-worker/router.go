package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// Router is a core.Queue that dispatches each job to the queue its source
// belongs on.
//
// docs/ARCHITECTURE.md puts one queue per rate-limit domain so a slow host
// cannot starve fast ones, with reserved concurrency per queue as the throttle.
// That only works if follow-on jobs land on the right queue: an ERCOT discover
// job that fans out into fetches against a different host must not put that
// host's work behind ERCOT's concurrency limit. Without this, everything a
// worker enqueues goes back to the queue that invoked it and the separation is
// decorative.
//
// Routing is by exact Job.Source first, then by successively shorter dotted
// prefixes ("ercot.gis" → "ercot"), then the default queue. Receive, Delete and
// Extend delegate to the default queue: they are unused under Lambda, which is
// push-driven, and a message handle belongs to exactly one queue anyway.
type Router struct {
	def    core.Queue
	routes map[string]core.Queue
}

// NewRouter returns a Router over def, with per-source overrides.
//
// A nil or empty routes map yields a Router that behaves exactly like def, which
// is the common single-queue case.
func NewRouter(def core.Queue, routes map[string]core.Queue) (*Router, error) {
	if def == nil {
		return nil, fmt.Errorf("lambda-worker: Router needs a default queue")
	}
	r := &Router{def: def}
	if len(routes) > 0 {
		r.routes = make(map[string]core.Queue, len(routes))
		for source, q := range routes {
			if q == nil {
				return nil, fmt.Errorf("lambda-worker: nil queue routed for source %q", source)
			}
			r.routes[source] = q
		}
	}
	return r, nil
}

// QueueFor returns the queue a job with this source belongs on.
func (r *Router) QueueFor(source string) core.Queue {
	_, q := r.route(source)
	return q
}

// defaultRouteKey names the default queue in grouping. It cannot collide with a
// source name, which never contains a space.
const defaultRouteKey = " default"

// route returns both the matched route key and its queue. The key is used for
// grouping, in preference to the queue value itself: core.Queue is an interface,
// and using an interface as a map key panics at runtime if some implementation
// turns out not to be comparable.
func (r *Router) route(source string) (string, core.Queue) {
	if len(r.routes) > 0 {
		for s := source; s != ""; {
			if q, ok := r.routes[s]; ok {
				return s, q
			}
			i := strings.LastIndex(s, ".")
			if i < 0 {
				break
			}
			s = s[:i]
		}
	}
	return defaultRouteKey, r.def
}

// Enqueue groups jobs by their destination queue and sends each group.
//
// Grouping matters: sending one job per call would forfeit SendMessageBatch and
// turn a hundred-way discovery fan-out into a hundred API calls. Jobs are kept
// in their original relative order within each group so a partial failure is
// interpretable.
//
// The first error stops the send and is returned. Later groups are not
// attempted, because the usual cause — throttling or a permissions gap — applies
// to them too, and the retry that follows re-sends everything anyway.
func (r *Router) Enqueue(ctx context.Context, jobs []core.Job) error {
	if len(jobs) == 0 {
		return nil
	}
	if len(r.routes) == 0 {
		return r.def.Enqueue(ctx, jobs)
	}

	// order preserves the sequence in which destinations first appear, so the
	// send order is deterministic and does not depend on map iteration.
	var order []string
	queues := map[string]core.Queue{}
	grouped := map[string][]core.Job{}
	for _, job := range jobs {
		key, q := r.route(job.Source)
		if _, seen := grouped[key]; !seen {
			order = append(order, key)
			queues[key] = q
		}
		grouped[key] = append(grouped[key], job)
	}
	for _, key := range order {
		if err := queues[key].Enqueue(ctx, grouped[key]); err != nil {
			return err
		}
	}
	return nil
}

// Receive delegates to the default queue. Lambda is push-driven, so this is only
// reachable from a local runner.
func (r *Router) Receive(ctx context.Context, max int) ([]core.Message, error) {
	return r.def.Receive(ctx, max)
}

// Delete delegates to the default queue.
func (r *Router) Delete(ctx context.Context, m core.Message) error { return r.def.Delete(ctx, m) }

// Extend delegates to the default queue.
func (r *Router) Extend(ctx context.Context, m core.Message, d time.Duration) error {
	return r.def.Extend(ctx, m, d)
}

// Compile-time proof that the implementation satisfies the contract.
var _ core.Queue = (*Router)(nil)
