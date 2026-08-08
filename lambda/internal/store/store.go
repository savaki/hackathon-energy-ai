// Package store wraps DynamoDB access for project records.
package store

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Project is a single capital project stitched together from one or more sources.
type Project struct {
	PK         string    `dynamodbav:"pk" json:"-"` // PROJECT#<id>
	SK         string    `dynamodbav:"sk" json:"-"` // META
	ID         string    `dynamodbav:"id" json:"id"`
	Name       string    `dynamodbav:"name" json:"name"`
	Company    string    `dynamodbav:"company" json:"company"`
	Stage      string    `dynamodbav:"stage" json:"stage"` // concept, fel1, fel2, feed, ia, fid, construction, cod
	Confidence float64   `dynamodbav:"confidence" json:"confidence"`
	Sources    []string  `dynamodbav:"sources" json:"sources"`
	UpdatedAt  time.Time `dynamodbav:"updated_at" json:"updated_at"`
}

// Store provides access to the projects table.
type Store struct {
	client dynamoClient
	table  string
	now    func() time.Time
}

type dynamoClient interface {
	dynamodb.ScanAPIClient
	PutItem(context.Context, *dynamodb.PutItemInput, ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
}

// New builds a Store from the Lambda environment (TABLE_NAME).
func New(ctx context.Context) (*Store, error) {
	table := os.Getenv("TABLE_NAME")
	if table == "" {
		return nil, fmt.Errorf("TABLE_NAME not set")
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

// Put upserts a project record.
func (s *Store) Put(ctx context.Context, p Project) error {
	p.PK = "PROJECT#" + p.ID
	p.SK = "META"
	p.UpdatedAt = s.now().UTC()

	item, err := attributevalue.MarshalMap(p)
	if err != nil {
		return fmt.Errorf("marshal project: %w", err)
	}

	_, err = s.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(s.table),
		Item:      item,
	})
	return err
}

// List returns all project records.
func (s *Store) List(ctx context.Context) ([]Project, error) {
	var projects []Project

	paginator := dynamodb.NewScanPaginator(s.client, &dynamodb.ScanInput{
		TableName:        aws.String(s.table),
		FilterExpression: aws.String("sk = :meta"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":meta": &types.AttributeValueMemberS{Value: "META"},
		},
	})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("scan projects: %w", err)
		}

		var batch []Project
		if err := attributevalue.UnmarshalListOfMaps(page.Items, &batch); err != nil {
			return nil, fmt.Errorf("unmarshal projects: %w", err)
		}
		projects = append(projects, batch...)
	}

	return projects, nil
}
