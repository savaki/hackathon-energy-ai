package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type fakeDynamo struct {
	putInput   *dynamodb.PutItemInput
	putErr     error
	scanInputs []*dynamodb.ScanInput
	scanPages  []*dynamodb.ScanOutput
	scanErr    error
}

func (f *fakeDynamo) PutItem(_ context.Context, input *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.putInput = input
	return &dynamodb.PutItemOutput{}, f.putErr
}

func (f *fakeDynamo) Scan(_ context.Context, input *dynamodb.ScanInput, _ ...func(*dynamodb.Options)) (*dynamodb.ScanOutput, error) {
	f.scanInputs = append(f.scanInputs, input)
	if f.scanErr != nil {
		return nil, f.scanErr
	}
	if len(f.scanPages) == 0 {
		return &dynamodb.ScanOutput{}, nil
	}
	page := f.scanPages[0]
	f.scanPages = f.scanPages[1:]
	return page, nil
}

func TestNewRequiresTableName(t *testing.T) {
	t.Setenv("TABLE_NAME", "")
	if _, err := New(context.Background()); err == nil || err.Error() != "TABLE_NAME not set" {
		t.Fatalf("New error = %v", err)
	}
}

func TestPutBuildsProjectRecord(t *testing.T) {
	now := time.Date(2026, time.August, 8, 12, 34, 56, 0, time.FixedZone("CDT", -5*60*60))
	client := &fakeDynamo{}
	s := &Store{client: client, table: "projects", now: func() time.Time { return now }}

	err := s.Put(context.Background(), Project{
		ID:         "prj_123",
		Name:       "Ranger Creek",
		Company:    "Ranger Creek Power Partners",
		Stage:      "feed",
		Confidence: 0.85,
		Sources:    []string{"ercot", "puct"},
	})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if client.putInput == nil || *client.putInput.TableName != "projects" {
		t.Fatalf("PutItem input = %#v", client.putInput)
	}

	var got Project
	if err := attributevalue.UnmarshalMap(client.putInput.Item, &got); err != nil {
		t.Fatalf("unmarshal item: %v", err)
	}
	if got.PK != "PROJECT#prj_123" || got.SK != "META" {
		t.Fatalf("keys = %q %q", got.PK, got.SK)
	}
	if !got.UpdatedAt.Equal(now.UTC()) {
		t.Fatalf("updatedAt = %s, want %s", got.UpdatedAt, now.UTC())
	}
	if got.Name != "Ranger Creek" || got.Stage != "feed" || got.Confidence != 0.85 {
		t.Fatalf("project = %#v", got)
	}
}

func TestPutPropagatesDynamoError(t *testing.T) {
	want := errors.New("write failed")
	s := &Store{
		client: &fakeDynamo{putErr: want},
		table:  "projects",
		now:    time.Now,
	}
	if err := s.Put(context.Background(), Project{ID: "prj_123"}); !errors.Is(err, want) {
		t.Fatalf("Put error = %v, want %v", err, want)
	}
}

func TestListPaginatesAndUnmarshalsProjects(t *testing.T) {
	first := marshalProject(t, Project{PK: "PROJECT#one", SK: "META", ID: "one", Name: "One"})
	second := marshalProject(t, Project{PK: "PROJECT#two", SK: "META", ID: "two", Name: "Two"})
	lastKey := map[string]types.AttributeValue{"pk": &types.AttributeValueMemberS{Value: "PROJECT#one"}}
	client := &fakeDynamo{scanPages: []*dynamodb.ScanOutput{
		{Items: []map[string]types.AttributeValue{first}, LastEvaluatedKey: lastKey},
		{Items: []map[string]types.AttributeValue{second}},
	}}
	s := &Store{client: client, table: "projects", now: time.Now}

	projects, err := s.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(projects) != 2 || projects[0].ID != "one" || projects[1].ID != "two" {
		t.Fatalf("projects = %#v", projects)
	}
	if len(client.scanInputs) != 2 {
		t.Fatalf("scan calls = %d, want 2", len(client.scanInputs))
	}
	firstInput := client.scanInputs[0]
	if *firstInput.TableName != "projects" || *firstInput.FilterExpression != "sk = :meta" {
		t.Fatalf("first scan input = %#v", firstInput)
	}
	meta, ok := firstInput.ExpressionAttributeValues[":meta"].(*types.AttributeValueMemberS)
	if !ok || meta.Value != "META" {
		t.Fatalf(":meta = %#v", firstInput.ExpressionAttributeValues[":meta"])
	}
	if got := client.scanInputs[1].ExclusiveStartKey; len(got) != 1 {
		t.Fatalf("second ExclusiveStartKey = %#v", got)
	}
}

func TestListPropagatesScanError(t *testing.T) {
	want := errors.New("scan failed")
	s := &Store{client: &fakeDynamo{scanErr: want}, table: "projects", now: time.Now}
	_, err := s.List(context.Background())
	if !errors.Is(err, want) {
		t.Fatalf("List error = %v, want %v", err, want)
	}
}

func TestListReportsInvalidProjectItem(t *testing.T) {
	client := &fakeDynamo{scanPages: []*dynamodb.ScanOutput{{
		Items: []map[string]types.AttributeValue{{
			"id":         &types.AttributeValueMemberS{Value: "bad"},
			"confidence": &types.AttributeValueMemberS{Value: "not-a-number"},
		}},
	}}}
	s := &Store{client: client, table: "projects", now: time.Now}
	if _, err := s.List(context.Background()); err == nil {
		t.Fatal("expected invalid item error")
	}
}

func marshalProject(t *testing.T, project Project) map[string]types.AttributeValue {
	t.Helper()
	item, err := attributevalue.MarshalMap(project)
	if err != nil {
		t.Fatalf("marshal project: %v", err)
	}
	return item
}
