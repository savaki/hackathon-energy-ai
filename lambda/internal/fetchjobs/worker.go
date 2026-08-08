package fetchjobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/fetchpipeline"
)

type workerDynamo interface {
	GetItem(context.Context, *dynamodb.GetItemInput, ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	UpdateItem(context.Context, *dynamodb.UpdateItemInput, ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
}

type pipelineRunner interface {
	Run(context.Context, fetchpipeline.RunRequest) (fetchpipeline.RunResult, error)
}

type Worker struct {
	dynamo   workerDynamo
	pipeline pipelineRunner
	table    string
	now      func() time.Time
}

func NewWorker(dynamoClient workerDynamo, pipeline pipelineRunner, table string) (*Worker, error) {
	if dynamoClient == nil || pipeline == nil || table == "" {
		return nil, errors.New("worker requires DynamoDB, pipeline, and fetch jobs table")
	}
	return &Worker{dynamo: dynamoClient, pipeline: pipeline, table: table, now: time.Now}, nil
}

func (w *Worker) Handle(ctx context.Context, event events.SQSEvent) (events.SQSEventResponse, error) {
	var response events.SQSEventResponse
	for _, record := range event.Records {
		var job Job
		if err := json.Unmarshal([]byte(record.Body), &job); err != nil {
			// Poison messages cannot become valid on retry.
			continue
		}
		if err := w.process(ctx, job); err != nil {
			response.BatchItemFailures = append(response.BatchItemFailures,
				events.SQSBatchItemFailure{ItemIdentifier: record.MessageId})
		}
	}
	return response, nil
}

func (w *Worker) process(ctx context.Context, job Job) error {
	if job.Source != fetchpipeline.RegisteredSource || job.JobKey == "" || job.JobVersion < 1 {
		return nil
	}
	current, err := w.dynamo.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      &w.table,
		Key:            map[string]types.AttributeValue{"pk": &types.AttributeValueMemberS{Value: job.JobKey}},
		ConsistentRead: boolPointer(true),
	})
	if err != nil {
		return fmt.Errorf("read job: %w", err)
	}
	version := number(current.Item, "version")
	fetchedVersion := number(current.Item, "fetched_version")
	if version > job.JobVersion || fetchedVersion >= job.JobVersion {
		return nil
	}

	started := w.now().UTC()
	if _, err := w.dynamo.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:           &w.table,
		Key:                 map[string]types.AttributeValue{"pk": &types.AttributeValueMemberS{Value: job.JobKey}},
		UpdateExpression:    strptr("SET #status = :running, #started_at = :started"),
		ConditionExpression: strptr("#version = :version AND (attribute_not_exists(#fetched_version) OR #fetched_version < :version)"),
		ExpressionAttributeNames: map[string]string{
			"#status": "status", "#started_at": "started_at", "#version": "version", "#fetched_version": "fetched_version",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":running": &types.AttributeValueMemberS{Value: "RUNNING"},
			":started": &types.AttributeValueMemberS{Value: started.Format(time.RFC3339)},
			":version": &types.AttributeValueMemberN{Value: strconv.FormatInt(job.JobVersion, 10)},
		},
	}); err != nil {
		var conditional *types.ConditionalCheckFailedException
		if errors.As(err, &conditional) {
			return nil
		}
		return fmt.Errorf("mark job running: %w", err)
	}

	from, fromErr := time.Parse("2006-01-02", job.From)
	to, toErr := time.Parse("2006-01-02", job.To)
	if fromErr != nil || toErr != nil || from.After(to) {
		err := fmt.Errorf("invalid job range %q..%q", job.From, job.To)
		w.markError(ctx, job, err)
		return err
	}
	result, runErr := w.pipeline.Run(ctx, fetchpipeline.RunRequest{
		From: from, To: to, JobKey: job.JobKey, JobVersion: job.JobVersion,
	})
	if runErr != nil {
		w.markError(ctx, job, runErr)
		return runErr
	}

	finished := w.now().UTC()
	durationMS := finished.Sub(started).Milliseconds()
	counts := &types.AttributeValueMemberM{Value: map[string]types.AttributeValue{
		"raw_object_count": &types.AttributeValueMemberN{Value: strconv.Itoa(result.RawObjectCount)},
		"record_count":     &types.AttributeValueMemberN{Value: strconv.Itoa(result.RecordCount)},
		"signal_count":     &types.AttributeValueMemberN{Value: strconv.Itoa(result.SignalCount)},
		"rejected_count":   &types.AttributeValueMemberN{Value: strconv.Itoa(result.RejectedCount)},
	}}
	_, err = w.dynamo.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:           &w.table,
		Key:                 map[string]types.AttributeValue{"pk": &types.AttributeValueMemberS{Value: job.JobKey}},
		UpdateExpression:    strptr("SET #status = :done, #fetched_version = :version, #last_run_at = :finished, #duration_ms = :duration, #counts = :counts REMOVE #error"),
		ConditionExpression: strptr("#version = :version AND (attribute_not_exists(#fetched_version) OR #fetched_version < :version)"),
		ExpressionAttributeNames: map[string]string{
			"#status": "status", "#fetched_version": "fetched_version", "#last_run_at": "last_run_at",
			"#duration_ms": "duration_ms", "#counts": "counts", "#error": "error", "#version": "version",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":done":     &types.AttributeValueMemberS{Value: "DONE"},
			":version":  &types.AttributeValueMemberN{Value: strconv.FormatInt(job.JobVersion, 10)},
			":finished": &types.AttributeValueMemberS{Value: finished.Format(time.RFC3339)},
			":duration": &types.AttributeValueMemberN{Value: strconv.FormatInt(durationMS, 10)},
			":counts":   counts,
		},
	})
	if err != nil {
		var conditional *types.ConditionalCheckFailedException
		if errors.As(err, &conditional) {
			return nil
		}
		return fmt.Errorf("complete job: %w", err)
	}
	return nil
}

func (w *Worker) markError(ctx context.Context, job Job, runErr error) {
	message := runErr.Error()
	if len(message) > 1000 {
		message = message[:1000]
	}
	_, _ = w.dynamo.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:           &w.table,
		Key:                 map[string]types.AttributeValue{"pk": &types.AttributeValueMemberS{Value: job.JobKey}},
		UpdateExpression:    strptr("SET #status = :error_status, #error = :error"),
		ConditionExpression: strptr("#version = :version"),
		ExpressionAttributeNames: map[string]string{
			"#status": "status", "#error": "error", "#version": "version",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":error_status": &types.AttributeValueMemberS{Value: "ERROR"},
			":error":        &types.AttributeValueMemberS{Value: strings.TrimSpace(message)},
			":version":      &types.AttributeValueMemberN{Value: strconv.FormatInt(job.JobVersion, 10)},
		},
	})
}

func number(item map[string]types.AttributeValue, name string) int64 {
	v, ok := item[name].(*types.AttributeValueMemberN)
	if !ok {
		return 0
	}
	n, _ := strconv.ParseInt(v.Value, 10, 64)
	return n
}

func boolPointer(v bool) *bool { return &v }
