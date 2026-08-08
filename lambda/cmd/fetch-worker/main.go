// Command fetch-worker consumes versioned fetch jobs and runs the PUCT
// S3 -> OpenAI ADK -> DynamoDB vertical slice.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/aws/aws-lambda-go/lambda"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/fetchjobs"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/fetchpipeline"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/secretconfig"
)

func main() {
	handler, err := bootstrap(context.Background())
	if err != nil {
		slog.Error("fetch-worker: cold start failed", "error", err)
		os.Exit(1)
	}
	lambda.Start(handler.Handle)
}

func bootstrap(ctx context.Context) (*fetchjobs.Worker, error) {
	projectsTable := os.Getenv("TABLE_NAME")
	fetchJobsTable := os.Getenv("FETCH_JOBS_TABLE")
	bucket := os.Getenv("DATA_BUCKET")
	contactEmail := os.Getenv("CONTACT_EMAIL")
	secretName := os.Getenv("SECRET_NAME")
	modelName := os.Getenv("OPENAI_MODEL")
	for name, value := range map[string]string{
		"TABLE_NAME": projectsTable, "FETCH_JOBS_TABLE": fetchJobsTable,
		"DATA_BUCKET": bucket, "CONTACT_EMAIL": contactEmail,
		"SECRET_NAME": secretName, "OPENAI_MODEL": modelName,
	} {
		if value == "" {
			return nil, fmt.Errorf("%s is required", name)
		}
	}

	awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load AWS config: %w", err)
	}
	apiKey, err := secretconfig.OpenAIKey(ctx, secretsmanager.NewFromConfig(awsCfg), secretName)
	if err != nil {
		return nil, err
	}
	openAIModel, err := fetchpipeline.NewOpenAIModel(apiKey, modelName)
	if err != nil {
		return nil, err
	}
	evaluator, err := fetchpipeline.NewEvaluator(openAIModel)
	if err != nil {
		return nil, err
	}
	puct, err := fetchpipeline.NewPUCTClient(contactEmail)
	if err != nil {
		return nil, err
	}
	dynamoClient := dynamodb.NewFromConfig(awsCfg)
	pipeline, err := fetchpipeline.NewPipeline(fetchpipeline.PipelineOptions{
		Fetcher: puct, Evaluator: evaluator,
		S3: s3.NewFromConfig(awsCfg), DynamoDB: dynamoClient,
		Bucket: bucket, ProjectsTable: projectsTable, Model: modelName,
		Logger: slog.Default(),
	})
	if err != nil {
		return nil, err
	}
	return fetchjobs.NewWorker(dynamoClient, pipeline, fetchJobsTable)
}
