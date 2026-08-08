// Command fetch-local fetches PUCT daily filings for a date range and runs the
// OpenAI evaluator over each filing, writing one JSON line per filing to
// stdout-specified output. Local development tool for building page data before
// the deployed pipeline is live.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sync"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/fetchpipeline"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/secretconfig"
)

type line struct {
	Filing     fetchpipeline.DailyFiling `json:"filing"`
	Evaluation *fetchpipeline.Evaluation `json:"evaluation,omitempty"`
	Error      string                    `json:"error,omitempty"`
}

func main() {
	secretName := flag.String("secret-name", "dev/hackathon-energy-ai", "Secrets Manager secret name")
	modelName := flag.String("model", "gpt-5-mini", "OpenAI model")
	contact := flag.String("contact", "hackathon-energy-ai@mattho.dev", "contact email for PUCT requests")
	days := flag.Int("days", 5, "number of days back to fetch")
	limit := flag.Int("limit", 0, "max filings to evaluate (0 = all)")
	workers := flag.Int("workers", 8, "concurrent evaluations")
	out := flag.String("out", "evals.jsonl", "output JSONL path")
	flag.Parse()

	ctx := context.Background()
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
	client, err := fetchpipeline.NewPUCTClient(*contact)
	if err != nil {
		fatalf("create PUCT client: %v", err)
	}

	to := time.Now().UTC()
	from := to.AddDate(0, 0, -*days)
	fetched, err := client.Fetch(ctx, from, to)
	if err != nil {
		fatalf("fetch PUCT filings: %v", err)
	}
	filings, err := fetchpipeline.ParseDailyFilings(fetched.Body, fetched.SourceURL)
	if err != nil {
		fatalf("parse filings: %v", err)
	}
	fmt.Fprintf(os.Stderr, "fetched %d filings %s..%s\n", len(filings), from.Format("2006-01-02"), to.Format("2006-01-02"))
	if *limit > 0 && len(filings) > *limit {
		filings = filings[:*limit]
	}

	f, err := os.Create(*out)
	if err != nil {
		fatalf("create output: %v", err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	var mu sync.Mutex

	sem := make(chan struct{}, *workers)
	var wg sync.WaitGroup
	var done, relevant int
	for _, filing := range filings {
		wg.Add(1)
		sem <- struct{}{}
		go func(filing fetchpipeline.DailyFiling) {
			defer wg.Done()
			defer func() { <-sem }()
			record := fetchpipeline.RawRecord{
				RecordID:      filing.ControlNumber + "-" + filing.ItemNumber,
				Source:        fetchpipeline.Source,
				Dataset:       fetchpipeline.Dataset,
				SourceURL:     filing.DocumentsURL,
				FetchedAt:     fetched.FetchedAt,
				ObservedAt:    fetched.FetchedAt,
				SchemaVersion: 1,
				Payload:       filing,
			}
			evalCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			defer cancel()
			result, err := evaluator.Evaluate(evalCtx, record)
			mu.Lock()
			defer mu.Unlock()
			l := line{Filing: filing}
			if err != nil {
				l.Error = err.Error()
			} else {
				l.Evaluation = &result
				if result.Relevant {
					relevant++
				}
			}
			if err := enc.Encode(l); err != nil {
				fmt.Fprintf(os.Stderr, "encode: %v\n", err)
			}
			done++
			if done%25 == 0 {
				fmt.Fprintf(os.Stderr, "progress %d/%d (%d relevant)\n", done, len(filings), relevant)
			}
		}(filing)
	}
	wg.Wait()
	fmt.Fprintf(os.Stderr, "done: %d evaluated, %d relevant -> %s\n", done, relevant, *out)
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
