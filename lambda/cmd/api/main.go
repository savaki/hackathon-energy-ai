// api serves the web frontend and GraphQL API behind the API Gateway HTTP
// API. The gateway is a pure proxy; authentication (server-side Auth0 flow,
// signed session cookie) happens here — see internal/auth.
package main

import (
	"context"
	"log"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/app"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/auth"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
)

func main() {
	ctx := context.Background()

	s, err := store.New(ctx)
	if err != nil {
		log.Fatalf("init store: %v", err)
	}

	h, err := app.New(app.Options{Store: s, Auth: auth.New()})
	if err != nil {
		log.Fatalf("build handler: %v", err)
	}

	lambda.Start(httpadapter.NewV2(h).ProxyWithContext)
}
