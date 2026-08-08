package fetchjobs

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

type dispatchDynamoFake struct {
	calls int
	input *dynamodb.UpdateItemInput
}

func (f *dispatchDynamoFake) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.calls++
	f.input = in
	return &dynamodb.UpdateItemOutput{Attributes: map[string]types.AttributeValue{
		"version": &types.AttributeValueMemberN{Value: "7"},
	}}, nil
}

type dispatchSQSFake struct {
	calls int
	input *sqs.SendMessageInput
}

func (f *dispatchSQSFake) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	f.calls++
	f.input = in
	return &sqs.SendMessageOutput{}, nil
}

func TestDispatcherCreatesVersionedJob(t *testing.T) {
	db, queue := &dispatchDynamoFake{}, &dispatchSQSFake{}
	dispatcher, err := NewDispatcher(db, queue, "dev-hackathon-energy-ai--fetch_jobs", "queue-url")
	if err != nil {
		t.Fatal(err)
	}
	dispatcher.now = func() time.Time { return time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC) }
	event := events.DynamoDBEvent{Records: []events.DynamoDBEventRecord{{
		EventName: "INSERT",
		Change: events.DynamoDBStreamRecord{NewImage: map[string]events.DynamoDBAttributeValue{
			"pk":           events.NewStringAttribute("req_123"),
			"source":       events.NewStringAttribute("puct.daily"),
			"scheduled_at": events.NewStringAttribute("2026-08-08T12:00:00Z"),
		}},
	}}}

	if err := dispatcher.Handle(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if db.calls != 1 || queue.calls != 1 {
		t.Fatalf("calls: dynamodb=%d sqs=%d", db.calls, queue.calls)
	}
	var job Job
	if err := json.Unmarshal([]byte(*queue.input.MessageBody), &job); err != nil {
		t.Fatal(err)
	}
	if job.JobKey != "job_puct.daily:2026-08-08" || job.JobVersion != 7 || job.From != "2026-08-08" || job.To != "2026-08-08" {
		t.Fatalf("unexpected job: %#v", job)
	}
	if queue.input.DelaySeconds != 10 {
		t.Fatalf("delay = %d", queue.input.DelaySeconds)
	}
}

func TestDispatcherIgnoresJobWritesAndModifications(t *testing.T) {
	db, queue := &dispatchDynamoFake{}, &dispatchSQSFake{}
	dispatcher, err := NewDispatcher(db, queue, "table", "queue")
	if err != nil {
		t.Fatal(err)
	}
	event := events.DynamoDBEvent{Records: []events.DynamoDBEventRecord{
		{EventName: "INSERT", Change: events.DynamoDBStreamRecord{NewImage: map[string]events.DynamoDBAttributeValue{"pk": events.NewStringAttribute("job_puct.daily:2026-08-08")}}},
		{EventName: "MODIFY", Change: events.DynamoDBStreamRecord{NewImage: map[string]events.DynamoDBAttributeValue{"pk": events.NewStringAttribute("req_123")}}},
	}}
	if err := dispatcher.Handle(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if db.calls != 0 || queue.calls != 0 {
		t.Fatalf("unexpected calls: dynamodb=%d sqs=%d", db.calls, queue.calls)
	}
}
