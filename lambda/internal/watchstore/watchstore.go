// Package watchstore persists the projects a user is watching in the
// {env}-hackathon-energy-ai--watches DynamoDB table. Items are keyed by
// user_id (hash) + project_id (range), so one Query returns a user's list.
package watchstore

import (
	"context"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Watch is one project on one user's watch list. project_name is denormalized
// so the watching page can render a row even when the project has dropped out
// of the current page-data feed.
type Watch struct {
	UserID      string    `dynamodbav:"user_id" json:"user_id"`
	ProjectID   string    `dynamodbav:"project_id" json:"project_id"`
	ProjectName string    `dynamodbav:"project_name" json:"project_name"`
	CreatedAt   time.Time `dynamodbav:"created_at" json:"created_at"`
}

// Store provides access to the watches table.
type Store struct {
	client dynamoClient
	table  string
	now    func() time.Time
}

type dynamoClient interface {
	dynamodb.QueryAPIClient
	PutItem(context.Context, *dynamodb.PutItemInput, ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	DeleteItem(context.Context, *dynamodb.DeleteItemInput, ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
}

// New builds a Store from the Lambda environment (WATCH_TABLE_NAME).
func New(ctx context.Context) (*Store, error) {
	table := os.Getenv("WATCH_TABLE_NAME")
	if table == "" {
		return nil, fmt.Errorf("WATCH_TABLE_NAME not set")
	}

	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}

	return &Store{
		client: dynamodb.NewFromConfig(cfg),
		table:  table,
		now:    time.Now,
	}, nil
}

// Add starts watching a project; watching an already-watched project keeps the
// original created_at so the list order stays stable.
func (s *Store) Add(ctx context.Context, w Watch) (Watch, error) {
	if w.UserID == "" || w.ProjectID == "" {
		return Watch{}, fmt.Errorf("user_id and project_id are required")
	}

	existing, err := s.get(ctx, w.UserID, w.ProjectID)
	if err != nil {
		return Watch{}, err
	}
	switch {
	case existing != nil && w.ProjectName == existing.ProjectName:
		return *existing, nil
	case existing != nil:
		w.CreatedAt = existing.CreatedAt
	default:
		w.CreatedAt = s.now().UTC().Truncate(time.Second)
	}

	item, err := attributevalue.MarshalMap(w)
	if err != nil {
		return Watch{}, fmt.Errorf("marshal watch: %w", err)
	}
	if _, err := s.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(s.table),
		Item:      item,
	}); err != nil {
		return Watch{}, fmt.Errorf("put watch: %w", err)
	}
	return w, nil
}

// Remove stops watching a project. Removing a project that is not watched is
// not an error.
func (s *Store) Remove(ctx context.Context, userID, projectID string) error {
	if userID == "" || projectID == "" {
		return fmt.Errorf("user_id and project_id are required")
	}
	_, err := s.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: aws.String(s.table),
		Key:       key(userID, projectID),
	})
	if err != nil {
		return fmt.Errorf("delete watch: %w", err)
	}
	return nil
}

// List returns everything the user watches, most recently added first.
func (s *Store) List(ctx context.Context, userID string) ([]Watch, error) {
	if userID == "" {
		return nil, nil
	}

	var watches []Watch
	paginator := dynamodb.NewQueryPaginator(s.client, &dynamodb.QueryInput{
		TableName:              aws.String(s.table),
		KeyConditionExpression: aws.String("user_id = :user_id"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":user_id": &types.AttributeValueMemberS{Value: userID},
		},
	})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("query watches: %w", err)
		}
		var batch []Watch
		if err := attributevalue.UnmarshalListOfMaps(page.Items, &batch); err != nil {
			return nil, fmt.Errorf("unmarshal watches: %w", err)
		}
		watches = append(watches, batch...)
	}

	sort.SliceStable(watches, func(i, j int) bool {
		return watches[i].CreatedAt.After(watches[j].CreatedAt)
	})
	return watches, nil
}

func (s *Store) get(ctx context.Context, userID, projectID string) (*Watch, error) {
	out, err := s.client.Query(ctx, &dynamodb.QueryInput{
		TableName:              aws.String(s.table),
		KeyConditionExpression: aws.String("user_id = :user_id AND project_id = :project_id"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":user_id":    &types.AttributeValueMemberS{Value: userID},
			":project_id": &types.AttributeValueMemberS{Value: projectID},
		},
		Limit: aws.Int32(1),
	})
	if err != nil {
		return nil, fmt.Errorf("query watch: %w", err)
	}
	if len(out.Items) == 0 {
		return nil, nil
	}
	var w Watch
	if err := attributevalue.UnmarshalMap(out.Items[0], &w); err != nil {
		return nil, fmt.Errorf("unmarshal watch: %w", err)
	}
	return &w, nil
}

func key(userID, projectID string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{
		"user_id":    &types.AttributeValueMemberS{Value: userID},
		"project_id": &types.AttributeValueMemberS{Value: projectID},
	}
}
