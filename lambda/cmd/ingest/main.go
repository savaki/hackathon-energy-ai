// ingest runs on a schedule and pulls public data sources (ERCOT GIS, PUCT
// dockets, FERC eLibrary, ...) into the projects table.
package main

import (
	"context"
	"log"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
)

type handler struct {
	store *store.Store
}

func (h *handler) handle(ctx context.Context, event events.EventBridgeEvent) error {
	log.Printf("ingest triggered: source=%s detail-type=%s", event.Source, event.DetailType)

	// TODO: fetch and parse real sources. Placeholder record proves the
	// ingest -> DynamoDB -> API path end to end.
	err := h.store.Put(ctx, store.Project{
		ID:         "demo-ercot-24INR0001",
		Name:       "Sample Gas-to-Power Project",
		Company:    "Example Energy LLC",
		Stage:      "feed",
		Confidence: 0.8,
		Sources:    []string{"ercot-gis"},
	})
	if err != nil {
		return err
	}

	log.Printf("ingest complete")
	return nil
}

func main() {
	ctx := context.Background()

	s, err := store.New(ctx)
	if err != nil {
		log.Fatalf("init store: %v", err)
	}

	h := &handler{store: s}
	lambda.Start(h.handle)
}
