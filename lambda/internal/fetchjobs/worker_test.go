package fetchjobs

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/fetchpipeline"
)

type workerDynamoFake struct {
	item    map[string]types.AttributeValue
	updates []*dynamodb.UpdateItemInput
}

func (f *workerDynamoFake) GetItem(_ context.Context, _ *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	return &dynamodb.GetItemOutput{Item: f.item}, nil
}

func (f *workerDynamoFake) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.updates = append(f.updates, in)
	return &dynamodb.UpdateItemOutput{}, nil
}

type pipelineFake struct {
	calls   int
	request fetchpipeline.RunRequest
}

func (f *pipelineFake) Run(_ context.Context, request fetchpipeline.RunRequest) (fetchpipeline.RunResult, error) {
	f.calls++
	f.request = request
	return fetchpipeline.RunResult{RawObjectCount: 1, RecordCount: 2, SignalCount: 2}, nil
}

func sqsEvent(t *testing.T, job Job) events.SQSEvent {
	t.Helper()
	body, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	return events.SQSEvent{Records: []events.SQSMessage{{MessageId: "message-1", Body: string(body)}}}
}

func TestWorkerDropsCompletedVersion(t *testing.T) {
	db := &workerDynamoFake{item: map[string]types.AttributeValue{
		"version":         &types.AttributeValueMemberN{Value: "7"},
		"fetched_version": &types.AttributeValueMemberN{Value: "7"},
	}}
	pipeline := &pipelineFake{}
	worker, err := NewWorker(db, pipeline, "table")
	if err != nil {
		t.Fatal(err)
	}
	response, err := worker.Handle(context.Background(), sqsEvent(t, Job{
		JobKey: "job_puct.daily:2026-08-08", JobVersion: 7, Source: "puct.daily",
		From: "2026-08-08", To: "2026-08-08",
	}))
	if err != nil || len(response.BatchItemFailures) != 0 {
		t.Fatalf("response=%#v error=%v", response, err)
	}
	if pipeline.calls != 0 || len(db.updates) != 0 {
		t.Fatalf("completed job ran: pipeline=%d updates=%d", pipeline.calls, len(db.updates))
	}
}

func TestWorkerRunsAndCompletesCurrentVersion(t *testing.T) {
	db := &workerDynamoFake{item: map[string]types.AttributeValue{
		"version": &types.AttributeValueMemberN{Value: "7"},
	}}
	pipeline := &pipelineFake{}
	worker, err := NewWorker(db, pipeline, "table")
	if err != nil {
		t.Fatal(err)
	}
	worker.now = func() time.Time { return time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC) }
	response, err := worker.Handle(context.Background(), sqsEvent(t, Job{
		JobKey: "job_puct.daily:2026-08-08", JobVersion: 7, Source: "puct.daily",
		From: "2026-08-08", To: "2026-08-08",
	}))
	if err != nil || len(response.BatchItemFailures) != 0 {
		t.Fatalf("response=%#v error=%v", response, err)
	}
	if pipeline.calls != 1 || len(db.updates) != 2 {
		t.Fatalf("calls: pipeline=%d updates=%d", pipeline.calls, len(db.updates))
	}
	if got := pipeline.request.From.Format("2006-01-02"); got != "2026-08-08" {
		t.Fatalf("from = %s", got)
	}
	if pipeline.request.JobKey != "job_puct.daily:2026-08-08" || pipeline.request.JobVersion != 7 {
		t.Fatalf("protocol identity = %#v", pipeline.request)
	}
	if got := *db.updates[1].UpdateExpression; got == "" {
		t.Fatal("completion update is empty")
	}
}
