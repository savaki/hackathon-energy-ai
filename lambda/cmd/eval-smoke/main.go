// Command eval-smoke evaluates one PUCT daily-filing record from stdin without
// persisting it. It is intended to verify Secrets Manager and OpenAI wiring.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/fetchpipeline"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/secretconfig"
)

func main() {
	secretName := flag.String("secret-name", "dev/hackathon-energy-ai", "Secrets Manager secret name")
	modelName := flag.String("model", "gpt-5-mini", "OpenAI model")
	timeout := flag.Duration("timeout", 2*time.Minute, "evaluation timeout")
	flag.Parse()

	var record fetchpipeline.RawRecord
	if err := json.NewDecoder(os.Stdin).Decode(&record); err != nil {
		fatalf("decode record: %v", err)
	}
	if record.Source != fetchpipeline.Source || record.Dataset != fetchpipeline.Dataset {
		fatalf("expected %s/%s record, got %s/%s", fetchpipeline.Source, fetchpipeline.Dataset, record.Source, record.Dataset)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		fatalf("load AWS config: %v", err)
	}
	apiKey, err := secretconfig.OpenAIKey(ctx, secretsmanager.NewFromConfig(awsCfg), *secretName)
	if err != nil {
		fatalf("load OpenAI key: %v", err)
	}
	model, err := fetchpipeline.NewOpenAIModel(apiKey, *modelName)
	if err != nil {
		fatalf("create OpenAI model: %v", err)
	}
	evaluator, err := fetchpipeline.NewEvaluator(model)
	if err != nil {
		fatalf("create evaluator: %v", err)
	}
	result, err := evaluator.Evaluate(ctx, record)
	if err != nil {
		fatalf("evaluate: %v", err)
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		fatalf("encode result: %v", err)
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
