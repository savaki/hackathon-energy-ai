// server runs the Go side of the application locally: the embedded production
// frontend (if built) and GraphQL. For frontend HMR, browse Vite on :5173; it
// proxies the Go-owned routes here on :8080.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/app"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/gql"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/watchstore"
)

type memoryStore struct {
	projects []store.Project
}

func (m *memoryStore) List(context.Context) ([]store.Project, error) {
	return m.projects, nil
}

// memoryWatches stands in for the DynamoDB watches table so the watch UI works
// against `make dev` without AWS credentials. State lives for the process only.
type memoryWatches struct {
	mu      sync.Mutex
	watches map[string][]watchstore.Watch
}

func (m *memoryWatches) Add(_ context.Context, w watchstore.Watch) (watchstore.Watch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.watches[w.UserID] {
		if existing.ProjectID == w.ProjectID {
			return existing, nil
		}
	}
	w.CreatedAt = time.Now().UTC().Truncate(time.Second)
	m.watches[w.UserID] = append(m.watches[w.UserID], w)
	return w, nil
}

func (m *memoryWatches) Remove(_ context.Context, userID, projectID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.watches[userID] = slices.DeleteFunc(m.watches[userID], func(w watchstore.Watch) bool {
		return w.ProjectID == projectID
	})
	return nil
}

func (m *memoryWatches) List(_ context.Context, userID string) ([]watchstore.Watch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := slices.Clone(m.watches[userID])
	slices.Reverse(out) // most recently added first, as DynamoDB List orders
	return out, nil
}

func seededStore() *memoryStore {
	now := time.Now().UTC()
	return &memoryStore{projects: []store.Project{
		{
			ID:         "ercot-24INR0001",
			Name:       "Bluebonnet Gas-to-Power",
			Company:    "Bluebonnet Energy Partners LLC",
			Stage:      "feed",
			Confidence: 0.85,
			Sources:    []string{"ercot-gis", "puct-docket-56789"},
			UpdatedAt:  now,
		},
		{
			ID:         "ercot-25INR0142",
			Name:       "Caprock BTM Data Center Power",
			Company:    "Caprock Digital Infrastructure",
			Stage:      "fel2",
			Confidence: 0.6,
			Sources:    []string{"ercot-rioo", "tceq-air-permit"},
			UpdatedAt:  now.Add(-2 * time.Hour),
		},
		{
			ID:         "ferc-EL26-101",
			Name:       "Sabine Peaker Expansion",
			Company:    "Gulf Coast Generation Co",
			Stage:      "concept",
			Confidence: 0.4,
			Sources:    []string{"ferc-elibrary"},
			UpdatedAt:  now.Add(-26 * time.Hour),
		},
	}}
}

func main() {
	ctx := context.Background()

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	var st gql.Store
	if os.Getenv("TABLE_NAME") != "" {
		s, err := store.New(ctx)
		if err != nil {
			log.Fatalf("init store: %v", err)
		}
		st = s
		log.Printf("using DynamoDB table %s", os.Getenv("TABLE_NAME"))
	} else {
		st = seededStore()
		log.Printf("TABLE_NAME not set; using in-memory store with sample data")
	}

	var watches gql.Watches
	if os.Getenv("WATCH_TABLE_NAME") != "" {
		w, err := watchstore.New(ctx)
		if err != nil {
			log.Fatalf("init watch store: %v", err)
		}
		watches = w
		log.Printf("using DynamoDB watches table %s", os.Getenv("WATCH_TABLE_NAME"))
	} else {
		watches = &memoryWatches{watches: map[string][]watchstore.Watch{}}
		log.Printf("WATCH_TABLE_NAME not set; watch list is in-memory for this process")
	}

	h, err := app.New(app.Options{Store: st, Watches: watches, GraphiQL: true})
	if err != nil {
		log.Fatalf("build handler: %v", err)
	}

	log.Printf("Go app listening at http://localhost:%s (use http://localhost:5173 for Vite HMR)", port)
	log.Fatal(http.ListenAndServe(":"+port, h))
}
