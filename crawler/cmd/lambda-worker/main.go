// Command lambda-worker is the SQS-triggered Lambda entrypoint.
//
// It resolves each message's Job.Source through internal/registry and runs the
// matching crawler. Adding a source is a registration in that registry, never a
// change to this binary.
//
// # Build
//
// The deployment artifact is a statically linked arm64 executable named
// bootstrap, for the provided.al2023 runtime on Graviton:
//
//	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o bootstrap ./cmd/lambda-worker
//	zip bootstrap.zip bootstrap
//
// CGO_ENABLED=0 is not incidental. The local state store uses modernc.org/sqlite
// precisely so that the whole tree cross-compiles without a build container; a
// cgo dependency creeping in would break this build long before it broke
// anything else.
//
// # Configuration
//
// Every setting comes from the environment and is validated at cold start. See
// config.go for the variables and NOTES-aws.md for the deploy runbook.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awsdynamodb "github.com/aws/aws-sdk-go-v2/service/dynamodb"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	awssqs "github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
	"github.com/matt/energy-crawler/internal/logging"
	statedynamodb "github.com/matt/energy-crawler/internal/state/dynamodb"
	stores3 "github.com/matt/energy-crawler/internal/store/s3"

	"github.com/matt/energy-crawler/internal/queue/sqs"
	"github.com/matt/energy-crawler/internal/registry"
	// Every source crawler is constructed and registered by internal/sources/all,
	// which cmd/crawlctl uses too — so the local CLI and this binary cannot
	// disagree about which sources exist. A blank import would register nothing:
	// no source package self-registers from init, because several constructors
	// take a compliance decision that has to be visible at a call site.
	sourcesall "github.com/matt/energy-crawler/internal/sources/all"
)

// coldStartTimeout bounds the AWS SDK's own configuration resolution, which can
// otherwise reach for IMDS and sit there. A Lambda that cannot configure itself
// should fail fast and be retried, not consume its whole init window.
const coldStartTimeout = 10 * time.Second

func main() {
	handler, err := bootstrap(os.Getenv)
	if err != nil {
		// Cold-start failures must be loud and terminal. Starting with a
		// half-configured worker would turn a missing environment variable into a
		// stream of per-message errors that all look like source problems.
		slog.New(slog.NewJSONHandler(os.Stderr, nil)).Error("lambda-worker: cold start failed", "error", err)
		os.Exit(1)
	}
	lambda.Start(handler.Handle)
}

// bootstrap builds the handler once, at cold start.
//
// Everything expensive — SDK configuration, service clients, the HTTP client's
// connection pool, the robots.txt cache and the per-host rate limiters — is
// created here and reused across every warm invocation. Building any of it
// inside the handler would re-resolve credentials, re-open TLS connections and
// reset the politeness budget on every message, which is both slow and impolite:
// the rate limiters and the robots cache live on the fetch client, so two
// clients mean two politeness budgets against the same origin.
//
// getenv is a parameter so the wiring is exercisable from a test without
// mutating process state.
func bootstrap(getenv func(string) string) (*Handler, error) {
	cfg, err := LoadConfig(getenv)
	if err != nil {
		return nil, err
	}

	log := logging.JSON(os.Stdout, cfg.LogLevel)
	clk := clock.Real()

	// Registering the sources at cold start, before any client is built, means
	// a wiring mistake fails the invocation immediately rather than after the
	// SDK has resolved credentials.
	if err := sourcesall.Register(registry.Default(), sourcesall.Config{
		FERCAPIKey: getenv(sourcesall.EnvFERCAPIKey),
	}); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), coldStartTimeout)
	defer cancel()
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("lambda-worker: load AWS configuration: %w", err)
	}

	sqsClient := awssqs.NewFromConfig(awsCfg)

	store, err := stores3.New(stores3.Options{
		Client: awss3.NewFromConfig(awsCfg),
		Bucket: cfg.ArtifactBucket,
	})
	if err != nil {
		return nil, err
	}

	state, err := statedynamodb.New(statedynamodb.Options{
		Client:    awsdynamodb.NewFromConfig(awsCfg),
		TableName: cfg.StateTable,
		Clock:     clk,
	})
	if err != nil {
		return nil, err
	}

	defaultQueue, err := sqs.New(sqs.Options{
		Client:   sqsClient,
		QueueURL: cfg.QueueURL,
		Clock:    clk,
		Log:      log,
	})
	if err != nil {
		return nil, err
	}

	routes := make(map[string]core.Queue, len(cfg.QueueRoutes))
	for source, url := range cfg.QueueRoutes {
		q, qErr := sqs.New(sqs.Options{Client: sqsClient, QueueURL: url, Clock: clk, Log: log})
		if qErr != nil {
			return nil, fmt.Errorf("lambda-worker: queue route for %q: %w", source, qErr)
		}
		routes[source] = q
	}
	router, err := NewRouter(defaultQueue, routes)
	if err != nil {
		return nil, err
	}

	// One fetch client per process, as internal/fetch requires: it owns the
	// per-host token buckets and the robots.txt cache.
	http := fetch.New(fetch.Config{
		UserAgent: cfg.UserAgent,
		HostRates: cfg.HostRates,
		State:     state,
		Clock:     clk,
		Log:       log,
	})

	handler, err := NewHandler(Deps{
		Registry: registry.Default(),
		Crawler: core.Deps{
			HTTP:  http,
			Store: store,
			Queue: router,
			State: state,
			Clock: clk,
			Log:   log,
		},
		Queue:          router,
		Clock:          clk,
		Log:            log,
		DeadlineMargin: cfg.DeadlineMargin,
		MaxRequeues:    cfg.MaxRequeues,
	})
	if err != nil {
		return nil, err
	}

	log.Info("lambda-worker: ready",
		"bucket", cfg.ArtifactBucket,
		"table", cfg.StateTable,
		"queue_url", cfg.QueueURL,
		"queue_routes", len(cfg.QueueRoutes),
		"sources", registry.Names(),
		"deadline_margin", cfg.DeadlineMargin.String(),
		"max_requeues", cfg.MaxRequeues,
		"user_agent", cfg.UserAgent)
	return handler, nil
}
