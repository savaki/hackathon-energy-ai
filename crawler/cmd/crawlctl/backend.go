package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awsdynamodb "github.com/aws/aws-sdk-go-v2/service/dynamodb"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	awssqs "github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
	"github.com/matt/energy-crawler/internal/logging"
	queuelocal "github.com/matt/energy-crawler/internal/queue/local"
	queuesqs "github.com/matt/energy-crawler/internal/queue/sqs"
	statedynamodb "github.com/matt/energy-crawler/internal/state/dynamodb"
	"github.com/matt/energy-crawler/internal/state/sqlite"
	storelocal "github.com/matt/energy-crawler/internal/store/local"
	stores3 "github.com/matt/energy-crawler/internal/store/s3"
)

const (
	// awsConfigTimeout bounds the AWS SDK's own configuration resolution, which
	// can otherwise reach for IMDS and sit there. Mirrors cmd/lambda-worker.
	awsConfigTimeout = 10 * time.Second
	// Local backfills include very large government bulk responses and can run
	// much longer than Lambda-sized work units.
	localRequestTimeout  = 10 * time.Minute
	localMaxBodyBytes    = 1 << 30
	localQueueVisibility = 15 * time.Minute
)

// backend is the set of adapters a subcommand works through, plus the concrete
// local handles that some subcommands legitimately need.
//
// Store, Queue and State are the contract types, so command code is identical
// on both backends. LocalQueue is the exception and is deliberately typed: the
// dead-letter spool and the queue-depth counters are local-runner concepts with
// no place in core.Queue — in AWS the equivalents are a redrive policy and a
// CloudWatch metric, not an interface method.
type backend struct {
	Store core.ObjectStore
	Queue core.Queue
	State core.StateStore
	HTTP  core.HTTPClient
	Clock core.Clock
	Log   core.Logger

	// LocalQueue is non-nil only on the local backend.
	LocalQueue *queuelocal.Queue

	closers []io.Closer
}

// Deps returns the injected environment a crawler runs against.
func (b *backend) Deps() core.Deps {
	return core.Deps{
		HTTP:  b.HTTP,
		Store: b.Store,
		Queue: b.Queue,
		State: b.State,
		Clock: b.Clock,
		Log:   b.Log,
	}
}

// Close releases every resource the backend opened, in reverse order. It
// reports the first failure but always attempts them all: leaving a SQLite
// handle open because the queue failed to close would strand a lock file.
func (b *backend) Close() error {
	var errs []error
	for i := len(b.closers) - 1; i >= 0; i-- {
		if err := b.closers[i].Close(); err != nil {
			errs = append(errs, err)
		}
	}
	b.closers = nil
	return errors.Join(errs...)
}

// openBackend builds the adapters selected by --backend.
//
// It is the only place in the CLI that knows which backend is in use. Every
// subcommand takes a *backend and works through the interfaces, which is the
// same seam docs/ARCHITECTURE.md describes between the laptop and Lambda.
func (a *app) openBackend(ctx context.Context) (*backend, error) {
	if err := a.global.validate(); err != nil {
		return nil, err
	}

	level, err := parseLogLevel(a.global.LogLevel)
	if err != nil {
		return nil, usageErrorf("%s", err)
	}
	// Logs go to stderr so that --json output on stdout stays a single
	// parseable document.
	log := logging.Text(a.stderr, level)
	if a.global.JSON {
		log = logging.JSON(a.stderr, level)
	}
	clk := clock.Real()

	b := &backend{Clock: clk, Log: log}
	if a.global.Backend == backendAWS {
		err = a.openAWSBackend(ctx, b)
	} else {
		err = a.openLocalBackend(b)
	}
	if err != nil {
		// Anything already opened must not leak just because a later adapter
		// failed to open.
		_ = b.Close()
		return nil, err
	}

	agent, _ := a.resolveUserAgent()
	// One fetch client per process: internal/fetch owns the per-host token
	// buckets and the robots.txt cache, so two clients would mean two
	// politeness budgets against the same origin.
	fetchCfg := fetch.Config{
		UserAgent: agent,
		State:     b.State,
		Clock:     clk,
		Log:       log,
	}
	if a.global.Backend == backendLocal {
		fetchCfg.RequestTimeout = localRequestTimeout
		fetchCfg.MaxBodyBytes = localMaxBodyBytes
	}
	b.HTTP = fetch.New(fetchCfg)
	return b, nil
}

// openLocalBackend wires the filesystem, the on-disk spool and SQLite.
func (a *app) openLocalBackend(b *backend) error {
	store, err := storelocal.New(a.global.DataDir)
	if err != nil {
		return fmt.Errorf("open object store at %q: %w", a.global.DataDir, err)
	}
	b.Store = store
	b.closers = append(b.closers, store)

	state, err := sqlite.Open(sqlite.Options{Path: a.global.StateDB, Clock: b.Clock})
	if err != nil {
		return fmt.Errorf("open state store at %q: %w", a.global.StateDB, err)
	}
	b.State = state
	b.closers = append(b.closers, state)

	q, err := queuelocal.New(queuelocal.Options{
		Root:              a.global.QueueDir,
		Clock:             b.Clock,
		Log:               b.Log,
		VisibilityTimeout: localQueueVisibility,
	})
	if err != nil {
		return fmt.Errorf("open queue spool at %q: %w", a.global.QueueDir, err)
	}
	b.Queue = q
	b.LocalQueue = q
	b.closers = append(b.closers, q)
	return nil
}

// openAWSBackend wires S3, DynamoDB and SQS from the ambient credential chain.
//
// The three resource names come from the same environment variables
// cmd/lambda-worker reads, so pointing crawlctl at a deployment is a matter of
// exporting what Terraform already outputs. All missing variables are reported
// at once: reporting one per attempt turns three omissions into three round
// trips.
func (a *app) openAWSBackend(ctx context.Context, b *backend) error {
	bucket := strings.TrimSpace(a.getenv(envArtifactBucket))
	table := strings.TrimSpace(a.getenv(envStateTable))
	queueURL := strings.TrimSpace(a.getenv(envQueueURL))

	var missing []string
	if bucket == "" {
		missing = append(missing, envArtifactBucket)
	}
	if table == "" {
		missing = append(missing, envStateTable)
	}
	if queueURL == "" {
		missing = append(missing, envQueueURL)
	}
	if len(missing) > 0 {
		return usageErrorf("--backend=aws needs %s in the environment (see NOTES-aws.md; "+
			"`terraform -chdir=deploy output` prints them)", strings.Join(missing, ", "))
	}

	cfgCtx, cancel := context.WithTimeout(ctx, awsConfigTimeout)
	defer cancel()
	awsCfg, err := awsconfig.LoadDefaultConfig(cfgCtx)
	if err != nil {
		return fmt.Errorf("load AWS configuration: %w", err)
	}

	store, err := stores3.New(stores3.Options{Client: awss3.NewFromConfig(awsCfg), Bucket: bucket})
	if err != nil {
		return fmt.Errorf("open S3 bucket %q: %w", bucket, err)
	}
	b.Store = store

	state, err := statedynamodb.New(statedynamodb.Options{
		Client:    awsdynamodb.NewFromConfig(awsCfg),
		TableName: table,
		Clock:     b.Clock,
	})
	if err != nil {
		return fmt.Errorf("open DynamoDB table %q: %w", table, err)
	}
	b.State = state

	q, err := queuesqs.New(queuesqs.Options{
		Client:   awssqs.NewFromConfig(awsCfg),
		QueueURL: queueURL,
		Clock:    b.Clock,
		Log:      b.Log,
	})
	if err != nil {
		return fmt.Errorf("open SQS queue %q: %w", queueURL, err)
	}
	b.Queue = q
	return nil
}
