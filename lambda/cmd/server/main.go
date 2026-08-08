// server runs the GraphQL API locally for development, with GraphiQL at
// /graphql. It uses DynamoDB when TABLE_NAME is set, otherwise an in-memory
// store seeded with sample projects.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/graphql-go/handler"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/gql"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
)

type memoryStore struct {
	projects []store.Project
}

func (m *memoryStore) List(context.Context) ([]store.Project, error) {
	return m.projects, nil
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

	schema, err := gql.NewSchema(st)
	if err != nil {
		log.Fatalf("build schema: %v", err)
	}

	http.Handle("/graphql", handler.New(&handler.Config{
		Schema:   &schema,
		Pretty:   true,
		GraphiQL: true,
	}))
	http.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("GraphiQL at http://localhost:%s/graphql", port)
	log.Fatal(http.ListenAndServe(":"+port, nil))
}
