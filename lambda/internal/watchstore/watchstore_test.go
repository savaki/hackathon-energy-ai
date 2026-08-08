package watchstore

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
	queryInputs []*dynamodb.QueryInput
	queryPages  []*dynamodb.QueryOutput
	queryErr    error
	putInput    *dynamodb.PutItemInput
	putErr      error
	deleteInput *dynamodb.DeleteItemInput
	deleteErr   error
}

func (f *fakeDynamo) Query(_ context.Context, input *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.queryInputs = append(f.queryInputs, input)
	if f.queryErr != nil {
		return nil, f.queryErr
	}
	if len(f.queryPages) == 0 {
		return &dynamodb.QueryOutput{}, nil
	}
	page := f.queryPages[0]
	f.queryPages = f.queryPages[1:]
	return page, nil
}

func (f *fakeDynamo) PutItem(_ context.Context, input *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.putInput = input
	return &dynamodb.PutItemOutput{}, f.putErr
}

func (f *fakeDynamo) DeleteItem(_ context.Context, input *dynamodb.DeleteItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	f.deleteInput = input
	return &dynamodb.DeleteItemOutput{}, f.deleteErr
}

func newStore(client dynamoClient, now time.Time) *Store {
	return &Store{client: client, table: "watches", now: func() time.Time { return now }}
}

func TestNewRequiresTableName(t *testing.T) {
	t.Setenv("WATCH_TABLE_NAME", "")
	if _, err := New(context.Background()); err == nil || err.Error() != "WATCH_TABLE_NAME not set" {
		t.Fatalf("New error = %v", err)
	}
}

func TestAddWritesSnakeCaseItem(t *testing.T) {
	now := time.Date(2026, time.August, 8, 12, 34, 56, 0, time.UTC)
	client := &fakeDynamo{}

	got, err := newStore(client, now).Add(context.Background(), Watch{
		UserID:      "usr_abc",
		ProjectID:   "prj_1",
		ProjectName: "Ranger Creek",
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if !got.CreatedAt.Equal(now) {
		t.Fatalf("createdAt = %s, want %s", got.CreatedAt, now)
	}
	if client.putInput == nil || *client.putInput.TableName != "watches" {
		t.Fatalf("PutItem input = %#v", client.putInput)
	}
	for _, attr := range []string{"user_id", "project_id", "project_name", "created_at"} {
		if _, ok := client.putInput.Item[attr]; !ok {
			t.Fatalf("item missing %q attribute: %#v", attr, client.putInput.Item)
		}
	}
}

func TestAddIsIdempotentAndKeepsOriginalCreatedAt(t *testing.T) {
	created := time.Date(2026, time.August, 1, 9, 0, 0, 0, time.UTC)
	existing := marshalWatch(t, Watch{UserID: "usr_abc", ProjectID: "prj_1", ProjectName: "Ranger Creek", CreatedAt: created})
	client := &fakeDynamo{queryPages: []*dynamodb.QueryOutput{{Items: []map[string]types.AttributeValue{existing}}}}

	got, err := newStore(client, created.Add(48*time.Hour)).Add(context.Background(), Watch{
		UserID:      "usr_abc",
		ProjectID:   "prj_1",
		ProjectName: "Ranger Creek",
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if !got.CreatedAt.Equal(created) {
		t.Fatalf("createdAt = %s, want the original %s", got.CreatedAt, created)
	}
	if client.putInput != nil {
		t.Fatal("unchanged watch was rewritten")
	}
}

func TestAddRequiresKeys(t *testing.T) {
	if _, err := newStore(&fakeDynamo{}, time.Now()).Add(context.Background(), Watch{ProjectID: "prj_1"}); err == nil {
		t.Fatal("expected error for missing user_id")
	}
}

func TestRemoveDeletesByCompositeKey(t *testing.T) {
	client := &fakeDynamo{}
	if err := newStore(client, time.Now()).Remove(context.Background(), "usr_abc", "prj_1"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	user, ok := client.deleteInput.Key["user_id"].(*types.AttributeValueMemberS)
	if !ok || user.Value != "usr_abc" {
		t.Fatalf("user_id key = %#v", client.deleteInput.Key["user_id"])
	}
	project, ok := client.deleteInput.Key["project_id"].(*types.AttributeValueMemberS)
	if !ok || project.Value != "prj_1" {
		t.Fatalf("project_id key = %#v", client.deleteInput.Key["project_id"])
	}
}

func TestRemovePropagatesDynamoError(t *testing.T) {
	want := errors.New("delete failed")
	err := newStore(&fakeDynamo{deleteErr: want}, time.Now()).Remove(context.Background(), "usr_abc", "prj_1")
	if !errors.Is(err, want) {
		t.Fatalf("Remove error = %v, want %v", err, want)
	}
}

func TestListPaginatesAndSortsNewestFirst(t *testing.T) {
	older := marshalWatch(t, Watch{UserID: "usr_abc", ProjectID: "prj_old", CreatedAt: time.Date(2026, time.July, 1, 0, 0, 0, 0, time.UTC)})
	newer := marshalWatch(t, Watch{UserID: "usr_abc", ProjectID: "prj_new", CreatedAt: time.Date(2026, time.August, 1, 0, 0, 0, 0, time.UTC)})
	lastKey := map[string]types.AttributeValue{"user_id": &types.AttributeValueMemberS{Value: "usr_abc"}}
	client := &fakeDynamo{queryPages: []*dynamodb.QueryOutput{
		{Items: []map[string]types.AttributeValue{older}, LastEvaluatedKey: lastKey},
		{Items: []map[string]types.AttributeValue{newer}},
	}}

	watches, err := newStore(client, time.Now()).List(context.Background(), "usr_abc")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(watches) != 2 || watches[0].ProjectID != "prj_new" || watches[1].ProjectID != "prj_old" {
		t.Fatalf("watches = %#v", watches)
	}
	if len(client.queryInputs) != 2 {
		t.Fatalf("query calls = %d, want 2", len(client.queryInputs))
	}
	if got := *client.queryInputs[0].KeyConditionExpression; got != "user_id = :user_id" {
		t.Fatalf("key condition = %q", got)
	}
}

func TestListWithoutUserReturnsNothing(t *testing.T) {
	client := &fakeDynamo{}
	watches, err := newStore(client, time.Now()).List(context.Background(), "")
	if err != nil || len(watches) != 0 {
		t.Fatalf("List = %#v, %v", watches, err)
	}
	if len(client.queryInputs) != 0 {
		t.Fatal("queried DynamoDB without a user id")
	}
}

func TestListPropagatesQueryError(t *testing.T) {
	want := errors.New("query failed")
	_, err := newStore(&fakeDynamo{queryErr: want}, time.Now()).List(context.Background(), "usr_abc")
	if !errors.Is(err, want) {
		t.Fatalf("List error = %v, want %v", err, want)
	}
}

func marshalWatch(t *testing.T, w Watch) map[string]types.AttributeValue {
	t.Helper()
	item, err := attributevalue.MarshalMap(w)
	if err != nil {
		t.Fatalf("marshal watch: %v", err)
	}
	return item
}
