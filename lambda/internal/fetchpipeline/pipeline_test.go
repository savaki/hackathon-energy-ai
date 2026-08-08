package fetchpipeline

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dynamodbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type fakeFetcher struct{ result FetchResult }

func (f fakeFetcher) Fetch(context.Context, time.Time, time.Time) (FetchResult, error) {
	return f.result, nil
}

type fakeEvaluator struct {
	order *[]string
}

func (f fakeEvaluator) Evaluate(_ context.Context, _ RawRecord) (Evaluation, error) {
	*f.order = append(*f.order, "evaluate")
	name := "Example Solar"
	return Evaluation{Relevant: true, Project: Project{CanonicalName: &name}, DataQualityFlags: []string{}}, nil
}

type fakeS3 struct {
	keys  []string
	order *[]string
}

func (f *fakeS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	_, _ = io.ReadAll(in.Body)
	f.keys = append(f.keys, *in.Key)
	if strings.HasPrefix(*in.Key, "records/") {
		*f.order = append(*f.order, "record_s3")
	}
	return &s3.PutObjectOutput{}, nil
}

type fakeDynamo struct {
	items []map[string]dynamodbtypes.AttributeValue
}

func (f *fakeDynamo) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.items = append(f.items, in.Item)
	return &dynamodb.PutItemOutput{}, nil
}

func TestPipelineWritesRecordBeforeEvaluationAndSignalBackpointer(t *testing.T) {
	page := `<table>
<tr><th>Control Number</th><th>Item Number</th><th>Item Type</th><th>Date Filed</th><th>Utility Type</th><th>Filing Party</th><th>Filing Description</th></tr>
<tr><td>57481</td><td>2</td><td>PRJ</td><td>8/8/2026</td><td>E</td><td>Example Energy LLC</td><td>Standard Generation Interconnection Agreement for Example Solar</td></tr>
</table>`
	fetchedAt := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	var order []string
	s3Client := &fakeS3{order: &order}
	dynamoClient := &fakeDynamo{}
	p, err := NewPipeline(PipelineOptions{
		Fetcher: fakeFetcher{result: FetchResult{
			Body: []byte(page), SourceURL: "https://interchange.puc.texas.gov/search/dailyfilings/",
			FetchedAt: fetchedAt, From: fetchedAt, To: fetchedAt,
		}},
		Evaluator: fakeEvaluator{order: &order}, S3: s3Client, DynamoDB: dynamoClient,
		Bucket: "dev-hackathon-energy-ai--data", ProjectsTable: "dev-hackathon-energy-ai--projects",
		Model: "test-model",
	})
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	p.now = func() time.Time { return fetchedAt.Add(time.Minute) }
	result, err := p.Run(context.Background(), RunRequest{From: fetchedAt, To: fetchedAt})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.RecordCount != 1 || result.SignalCount != 1 {
		t.Fatalf("result = %#v", result)
	}
	if strings.Join(order, ",") != "record_s3,evaluate" {
		t.Fatalf("operation order = %v", order)
	}
	if len(s3Client.keys) != 2 || !strings.HasPrefix(s3Client.keys[1], "records/puct/daily_filing/dt=2026-08-08/") {
		t.Fatalf("S3 keys = %v", s3Client.keys)
	}
	if len(dynamoClient.items) != 1 {
		t.Fatalf("DynamoDB writes = %d", len(dynamoClient.items))
	}
	item := dynamoClient.items[0]
	backpointer := item["raw_record_s3_key"].(*dynamodbtypes.AttributeValueMemberS).Value
	if backpointer != s3Client.keys[1] {
		t.Fatalf("raw_record_s3_key = %q, want %q", backpointer, s3Client.keys[1])
	}
	if got := item["evaluation_provider"].(*dynamodbtypes.AttributeValueMemberS).Value; got != "openai" {
		t.Fatalf("evaluation_provider = %q", got)
	}
}
