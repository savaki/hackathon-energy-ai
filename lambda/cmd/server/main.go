// server runs the Go side of the application locally: the embedded production
// frontend (if built), GraphQL, and the auth endpoints. For frontend HMR,
// browse Vite on :5173; it proxies the Go-owned routes here on :8080.
//
// Auth is disabled by default so the server runs offline; to exercise the
// real login flow set AUTH_DISABLED=false, SECRET_NAME, and BASE_URL.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/app"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/auth"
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

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	if os.Getenv("AUTH_DISABLED") == "" {
		os.Setenv("AUTH_DISABLED", "true")
		log.Printf("AUTH_DISABLED not set; disabling auth for local dev")
	}
	if os.Getenv("BASE_URL") == "" {
		// OAuth returns through Vite in the normal local workflow; Vite proxies
		// /callback back to this server. Cookies are host-scoped, not port-scoped.
		os.Setenv("BASE_URL", "http://localhost:5173")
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

	h, err := app.New(app.Options{Store: st, Auth: auth.New(), GraphiQL: true})
	if err != nil {
		log.Fatalf("build handler: %v", err)
	}

	log.Printf("Go app listening at http://localhost:%s (use http://localhost:5173 for Vite HMR)", port)
	log.Fatal(http.ListenAndServe(":"+port, h))
}
