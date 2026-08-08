package fetchpipeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type s3Putter interface {
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
}

type dynamoPutter interface {
	PutItem(context.Context, *dynamodb.PutItemInput, ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
}

type filingFetcher interface {
	Fetch(context.Context, time.Time, time.Time) (FetchResult, error)
}

type recordEvaluator interface {
	Evaluate(context.Context, RawRecord) (Evaluation, error)
}

type Pipeline struct {
	fetcher       filingFetcher
	evaluator     recordEvaluator
	s3            s3Putter
	dynamo        dynamoPutter
	bucket        string
	projectsTable string
	model         string
	now           func() time.Time
	log           *slog.Logger
}

type PipelineOptions struct {
	Fetcher       filingFetcher
	Evaluator     recordEvaluator
	S3            s3Putter
	DynamoDB      dynamoPutter
	Bucket        string
	ProjectsTable string
	Model         string
	Logger        *slog.Logger
}

func NewPipeline(o PipelineOptions) (*Pipeline, error) {
	switch {
	case o.Fetcher == nil:
		return nil, errors.New("pipeline fetcher is required")
	case o.Evaluator == nil:
		return nil, errors.New("pipeline evaluator is required")
	case o.S3 == nil:
		return nil, errors.New("pipeline S3 client is required")
	case o.DynamoDB == nil:
		return nil, errors.New("pipeline DynamoDB client is required")
	case o.Bucket == "":
		return nil, errors.New("pipeline bucket is required")
	case o.ProjectsTable == "":
		return nil, errors.New("pipeline projects table is required")
	case o.Model == "":
		return nil, errors.New("pipeline OpenAI model is required")
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Pipeline{
		fetcher: o.Fetcher, evaluator: o.Evaluator, s3: o.S3, dynamo: o.DynamoDB,
		bucket: o.Bucket, projectsTable: o.ProjectsTable, model: o.Model,
		now: time.Now, log: o.Logger,
	}, nil
}

func (p *Pipeline) Run(ctx context.Context, request RunRequest) (RunResult, error) {
	fetched, err := p.fetcher.Fetch(ctx, request.From, request.To)
	if err != nil {
		return RunResult{}, err
	}
	rawKey := rawArtifactKey(fetched)
	if err := p.putObject(ctx, rawKey, fetched.Body, "text/html", map[string]string{
		"source": Source, "dataset": Dataset, "source_url": fetched.SourceURL,
		"fetched_at":     fetched.FetchedAt.Format(time.RFC3339),
		"content_sha256": hashBytes(fetched.Body),
		"content_type":   "text/html",
		"job_key":        request.JobKey,
		"job_version":    strconv.FormatInt(request.JobVersion, 10),
	}); err != nil {
		return RunResult{}, fmt.Errorf("write raw source object: %w", err)
	}

	filings, err := ParseDailyFilings(fetched.Body, fetched.SourceURL)
	if err != nil {
		return RunResult{}, err
	}
	result := RunResult{RawObjectCount: 1, RecordCount: len(filings)}
	for _, filing := range filings {
		record, err := buildRawRecord(fetched, rawKey, filing)
		if err != nil {
			return result, err
		}
		recordBytes, err := json.Marshal(record)
		if err != nil {
			return result, fmt.Errorf("encode raw record %s: %w", record.RecordID, err)
		}
		recordKey := rawRecordKey(record)
		if err := p.putObject(ctx, recordKey, recordBytes, "application/json", map[string]string{
			"record_id": record.RecordID, "source": record.Source, "dataset": record.Dataset,
			"source_url": record.SourceURL, "artifact_key": record.ArtifactKey,
			"fetched_at": record.FetchedAt.Format(time.RFC3339), "job_key": request.JobKey,
			"job_version": strconv.FormatInt(request.JobVersion, 10),
		}); err != nil {
			return result, fmt.Errorf("write raw record %s: %w", record.RecordID, err)
		}

		evaluated, err := p.evaluator.Evaluate(ctx, record)
		if err != nil {
			return result, fmt.Errorf("evaluate raw record %s: %w", record.RecordID, err)
		}
		signal := NewSignal(record, recordKey, p.model, p.now(), evaluated)
		item, err := attributevalue.MarshalMap(signal)
		if err != nil {
			return result, fmt.Errorf("marshal signal %s: %w", record.RecordID, err)
		}
		if _, err := p.dynamo.PutItem(ctx, &dynamodb.PutItemInput{
			TableName: &p.projectsTable,
			Item:      item,
		}); err != nil {
			return result, fmt.Errorf("write signal %s: %w", record.RecordID, err)
		}
		result.SignalCount++
		if !signal.Relevant {
			result.RejectedCount++
		}
		p.log.Info("evaluated PUCT filing", "record_id", record.RecordID,
			"raw_record_s3_key", recordKey, "relevant", signal.Relevant)
	}
	return result, nil
}

func (p *Pipeline) putObject(ctx context.Context, key string, body []byte, contentType string, metadata map[string]string) error {
	_, err := p.s3.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &p.bucket, Key: &key, Body: bytes.NewReader(body),
		ContentType: &contentType, Metadata: metadata,
	})
	return err
}

func buildRawRecord(fetched FetchResult, artifactKey string, filing DailyFiling) (RawRecord, error) {
	observed, err := time.Parse("1/2/2006", filing.DateFiled)
	if err != nil {
		return RawRecord{}, fmt.Errorf("parse filing date %q: %w", filing.DateFiled, err)
	}
	payload, err := json.Marshal(filing)
	if err != nil {
		return RawRecord{}, err
	}
	return RawRecord{
		RecordID:      recordID(filing.ControlNumber, filing.ItemNumber),
		Source:        Source,
		Dataset:       Dataset,
		SourceURL:     filing.DocumentsURL,
		ArtifactKey:   artifactKey,
		FetchedAt:     fetched.FetchedAt.UTC(),
		ObservedAt:    observed.UTC(),
		ContentHash:   hashBytes(payload),
		SchemaVersion: 1,
		Payload:       filing,
	}, nil
}

func recordID(controlNumber, itemNumber string) string {
	return hashBytes([]byte(strings.Join([]string{Source, Dataset, controlNumber, itemNumber}, "\x1f")))
}

func rawArtifactKey(fetched FetchResult) string {
	return fmt.Sprintf("raw/%s/%s/%s/%s-daily-%s_%s.html",
		Source, Dataset, fetched.FetchedAt.Format("2006/01/02"),
		hashBytes(fetched.Body)[:12], fetched.From.Format("2006-01-02"), fetched.To.Format("2006-01-02"))
}

func rawRecordKey(record RawRecord) string {
	return fmt.Sprintf("records/%s/%s/dt=%s/%s.json",
		record.Source, record.Dataset, record.ObservedAt.Format("2006-01-02"), record.RecordID)
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
