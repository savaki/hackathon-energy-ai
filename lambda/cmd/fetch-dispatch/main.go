// Command fetch-dispatch turns request rows from the fetch_jobs DynamoDB stream
// into versioned SQS work.
package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/aws/aws-lambda-go/lambda"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/fetchjobs"
)

func main() {
	ctx := context.Background()
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		slog.Error("fetch-dispatch: load AWS config", "error", err)
		os.Exit(1)
	}
	handler, err := fetchjobs.NewDispatcher(
		dynamodb.NewFromConfig(cfg),
		sqs.NewFromConfig(cfg),
		os.Getenv("FETCH_JOBS_TABLE"),
		os.Getenv("FETCH_QUEUE_URL"),
	)
	if err != nil {
		slog.Error("fetch-dispatch: configure", "error", err)
		os.Exit(1)
	}
	lambda.Start(handler.Handle)
}
