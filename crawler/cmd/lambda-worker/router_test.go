package main

import (
	"context"
	"errors"
	"testing"

	"github.com/matt/energy-crawler/internal/core"
)

func job(source string) core.Job {
	return core.Job{Source: source, Kind: core.KindFetch}
}

func sources(jobs []core.Job) []string {
	out := make([]string, len(jobs))
	for i, j := range jobs {
		out[i] = j.Source
	}
	return out
}

func TestNewRouter_rejectsMissingQueues(t *testing.T) {
	t.Parallel()
	if _, err := NewRouter(nil, nil); err == nil {
		t.Fatalf("NewRouter with no default queue should fail")
	}
	if _, err := NewRouter(&recordingQueue{}, map[string]core.Queue{"ercot": nil}); err == nil {
		t.Fatalf("NewRouter with a nil route should fail")
	}
}

func TestRouter_withNoRoutesSendsEverythingToTheDefault(t *testing.T) {
	t.Parallel()
	def := &recordingQueue{}
	r, err := NewRouter(def, nil)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	if err := r.Enqueue(context.Background(), []core.Job{job("ercot.gis"), job("tceq.nsr")}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if got := len(def.enqueued()); got != 2 {
		t.Fatalf("default queue received %d jobs, want 2", got)
	}
}

// One queue per rate-limit domain only works if follow-on jobs land on the right
// queue — otherwise a slow host's work sits behind a fast host's concurrency
// limit and the separation is decorative.
func TestRouter_routesBySourceAndByDottedPrefix(t *testing.T) {
	t.Parallel()
	def := &recordingQueue{}
	ercot := &recordingQueue{}
	tceqNSR := &recordingQueue{}

	r, err := NewRouter(def, map[string]core.Queue{
		"ercot":    ercot,   // prefix: matches ercot.gis, ercot.archive
		"tceq.nsr": tceqNSR, // exact
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}

	jobs := []core.Job{
		job("ercot.gis"),
		job("tceq.nsr"),
		job("tceq.other"), // no route: falls through to the default
		job("ercot"),      // exact match on the prefix key itself
		job("ferc.mbr"),
		job("ercot.archive"),
	}
	if err := r.Enqueue(context.Background(), jobs); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	tests := []struct {
		name  string
		queue *recordingQueue
		want  []string
	}{
		{"ercot queue", ercot, []string{"ercot.gis", "ercot", "ercot.archive"}},
		{"tceq.nsr queue", tceqNSR, []string{"tceq.nsr"}},
		{"default queue", def, []string{"tceq.other", "ferc.mbr"}},
	}
	for _, tc := range tests {
		got := sources(tc.queue.enqueued())
		if len(got) != len(tc.want) {
			t.Fatalf("%s got %v, want %v", tc.name, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("%s got %v, want %v (order within a group must be preserved)", tc.name, got, tc.want)
			}
		}
	}
}

func TestRouter_moreSpecificRouteWins(t *testing.T) {
	t.Parallel()
	def := &recordingQueue{}
	broad := &recordingQueue{}
	narrow := &recordingQueue{}

	r, err := NewRouter(def, map[string]core.Queue{
		"ercot":     broad,
		"ercot.gis": narrow,
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	if err := r.Enqueue(context.Background(), []core.Job{job("ercot.gis"), job("ercot.archive")}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if got := sources(narrow.enqueued()); len(got) != 1 || got[0] != "ercot.gis" {
		t.Fatalf("narrow queue got %v, want [ercot.gis]", got)
	}
	if got := sources(broad.enqueued()); len(got) != 1 || got[0] != "ercot.archive" {
		t.Fatalf("broad queue got %v, want [ercot.archive]", got)
	}
}

func TestRouter_emptyEnqueueMakesNoCalls(t *testing.T) {
	t.Parallel()
	def := &recordingQueue{err: errors.New("must not be called")}
	r, err := NewRouter(def, nil)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	if err := r.Enqueue(context.Background(), nil); err != nil {
		t.Fatalf("Enqueue(nil) = %v, want nil", err)
	}
}

func TestRouter_firstErrorStopsTheSend(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("throttled")
	def := &recordingQueue{}
	ercot := &recordingQueue{err: sentinel}
	r, err := NewRouter(def, map[string]core.Queue{"ercot": ercot})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	// The ercot group appears first, so its failure must surface.
	if err := r.Enqueue(context.Background(), []core.Job{job("ercot.gis"), job("ferc.mbr")}); !errors.Is(err, sentinel) {
		t.Fatalf("Enqueue = %v, want %v", err, sentinel)
	}
}

func TestRouter_queueForResolvesTheDestination(t *testing.T) {
	t.Parallel()
	def := &recordingQueue{}
	ercot := &recordingQueue{}
	r, err := NewRouter(def, map[string]core.Queue{"ercot": ercot})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	if r.QueueFor("ercot.gis") != core.Queue(ercot) {
		t.Fatalf("QueueFor(ercot.gis) did not resolve to the ercot queue")
	}
	if r.QueueFor("ferc.mbr") != core.Queue(def) {
		t.Fatalf("QueueFor(ferc.mbr) did not resolve to the default queue")
	}
	if r.QueueFor("") != core.Queue(def) {
		t.Fatalf("QueueFor(\"\") did not resolve to the default queue")
	}
}

// Receive, Delete and Extend exist only for a local runner; under Lambda nothing
// calls them. They must still delegate somewhere sane rather than panicking.
func TestRouter_receiveDeleteExtendDelegateToTheDefaultQueue(t *testing.T) {
	t.Parallel()
	def := &recordingQueue{}
	r, err := NewRouter(def, map[string]core.Queue{"ercot": &recordingQueue{}})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	ctx := context.Background()
	if _, err := r.Receive(ctx, 1); err != nil {
		t.Fatalf("Receive: %v", err)
	}
	if err := r.Delete(ctx, core.Message{Handle: "h"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := r.Extend(ctx, core.Message{Handle: "h"}, 0); err != nil {
		t.Fatalf("Extend: %v", err)
	}
}
