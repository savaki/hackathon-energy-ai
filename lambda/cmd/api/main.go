// api serves the web frontend and GraphQL API behind the API Gateway HTTP API.
package main

import (
	"context"
	"io"
	"log"
	"os"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/app"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/watchstore"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/webapp"
)

func main() {
	ctx := context.Background()

	s, err := store.New(ctx)
	if err != nil {
		log.Fatalf("init store: %v", err)
	}

	// Watching is additive: if the table is missing the rest of the app still
	// serves rather than crash-looping the whole function.
	var watches *watchstore.Store
	if w, err := watchstore.New(ctx); err != nil {
		log.Printf("watch list disabled: %v", err)
	} else {
		watches = w
	}

	options := app.Options{Store: s, LiveData: liveData(ctx)}
	if watches != nil {
		options.Watches = watches
	}
	h, err := app.New(options)
	if err != nil {
		log.Fatalf("build handler: %v", err)
	}

	lambda.Start(httpadapter.NewV2(h).ProxyWithContext)
}

// liveData returns a getter for the pipeline-published data payloads in the
// DATA_BUCKET, or nil (embedded fallback only) when the bucket is not set.
func liveData(ctx context.Context) webapp.LiveGetter {
	bucket := os.Getenv("DATA_BUCKET")
	if bucket == "" {
		return nil
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		log.Printf("live data disabled, load AWS config: %v", err)
		return nil
	}
	client := s3.NewFromConfig(cfg)
	return func(ctx context.Context, key string) (io.ReadCloser, error) {
		out, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &key})
		if err != nil {
			return nil, err
		}
		return out.Body, nil
	}
}
