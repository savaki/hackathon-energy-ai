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
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/fetchpipeline"
)

type dispatchDynamo interface {
	UpdateItem(context.Context, *dynamodb.UpdateItemInput, ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
}

type dispatchSQS interface {
	SendMessage(context.Context, *sqs.SendMessageInput, ...func(*sqs.Options)) (*sqs.SendMessageOutput, error)
}

type Dispatcher struct {
	dynamo   dispatchDynamo
	sqs      dispatchSQS
	table    string
	queueURL string
	now      func() time.Time
}

func NewDispatcher(dynamoClient dispatchDynamo, sqsClient dispatchSQS, table, queueURL string) (*Dispatcher, error) {
	if dynamoClient == nil || sqsClient == nil || table == "" || queueURL == "" {
		return nil, errors.New("dispatcher requires DynamoDB, SQS, table, and queue URL")
	}
	return &Dispatcher{dynamo: dynamoClient, sqs: sqsClient, table: table, queueURL: queueURL, now: time.Now}, nil
}

type Job struct {
	JobKey     string `json:"job_key"`
	JobVersion int64  `json:"job_version"`
	Source     string `json:"source"`
	Scope      string `json:"scope"`
	From       string `json:"from"`
	To         string `json:"to"`
}

func (d *Dispatcher) Handle(ctx context.Context, event events.DynamoDBEvent) error {
	for _, record := range event.Records {
		if record.EventName != "INSERT" {
			continue
		}
		image := record.Change.NewImage
		pk := imageString(image, "pk")
		if !strings.HasPrefix(pk, "req_") {
			continue
		}
		if err := d.dispatch(ctx, image); err != nil {
			return fmt.Errorf("dispatch %s: %w", pk, err)
		}
	}
	return nil
}

func (d *Dispatcher) dispatch(ctx context.Context, image map[string]events.DynamoDBAttributeValue) error {
	source := imageString(image, "source")
	if source != fetchpipeline.RegisteredSource {
		return fmt.Errorf("unsupported source %q", source)
	}
	scope, from, to, err := requestRange(image)
	if err != nil {
		return err
	}
	jobKey := "job_" + source + ":" + scope
	now := d.now().UTC()
	ttl := now.Add(30 * 24 * time.Hour).Unix()
	out, err := d.dynamo.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &d.table,
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: jobKey},
		},
		UpdateExpression: strptr("SET #status = :pending, #source = :source, #scope = :scope, #from = :from, #to = :to, #last_requested_at = :now, #ttl = :ttl ADD #version :one"),
		ExpressionAttributeNames: map[string]string{
			"#status": "status", "#source": "source", "#scope": "scope", "#from": "from",
			"#to": "to", "#last_requested_at": "last_requested_at", "#ttl": "ttl", "#version": "version",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pending": &types.AttributeValueMemberS{Value: "PENDING"},
			":source":  &types.AttributeValueMemberS{Value: source},
			":scope":   &types.AttributeValueMemberS{Value: scope},
			":from":    &types.AttributeValueMemberS{Value: from},
			":to":      &types.AttributeValueMemberS{Value: to},
			":now":     &types.AttributeValueMemberS{Value: now.Format(time.RFC3339)},
			":ttl":     &types.AttributeValueMemberN{Value: strconv.FormatInt(ttl, 10)},
			":one":     &types.AttributeValueMemberN{Value: "1"},
		},
		ReturnValues: types.ReturnValueUpdatedNew,
	})
	if err != nil {
		return fmt.Errorf("version job: %w", err)
	}
	versionAttr, ok := out.Attributes["version"].(*types.AttributeValueMemberN)
	if !ok {
		return errors.New("version update returned no numeric version")
	}
	version, err := strconv.ParseInt(versionAttr.Value, 10, 64)
	if err != nil {
		return fmt.Errorf("parse returned version: %w", err)
	}
	body, err := json.Marshal(Job{
		JobKey: jobKey, JobVersion: version, Source: source,
		Scope: scope, From: from, To: to,
	})
	if err != nil {
		return err
	}
	delay := int32(10)
	_, err = d.sqs.SendMessage(ctx, &sqs.SendMessageInput{
		QueueUrl: &d.queueURL, MessageBody: stringPtr(string(body)), DelaySeconds: delay,
	})
	if err != nil {
		return fmt.Errorf("send job: %w", err)
	}
	return nil
}

func requestRange(image map[string]events.DynamoDBAttributeValue) (scope, from, to string, err error) {
	if scope = imageString(image, "scope"); scope != "" {
		if _, parseErr := time.Parse("2006-01-02", scope); parseErr != nil {
			return "", "", "", fmt.Errorf("invalid scope %q", scope)
		}
		return scope, scope, scope, nil
	}
	from, to = imageString(image, "from"), imageString(image, "to")
	if from != "" || to != "" {
		fromTime, fromErr := time.Parse("2006-01-02", from)
		toTime, toErr := time.Parse("2006-01-02", to)
		if fromErr != nil || toErr != nil || fromTime.After(toTime) {
			return "", "", "", fmt.Errorf("invalid range %q..%q", from, to)
		}
		return from + "_" + to, from, to, nil
	}
	scheduledAt := imageString(image, "scheduled_at")
	t, parseErr := time.Parse(time.RFC3339, scheduledAt)
	if parseErr != nil {
		return "", "", "", fmt.Errorf("invalid scheduled_at %q", scheduledAt)
	}
	scope = t.UTC().Format("2006-01-02")
	return scope, scope, scope, nil
}

func imageString(image map[string]events.DynamoDBAttributeValue, key string) string {
	v, ok := image[key]
	if !ok {
		return ""
	}
	return v.String()
}

func strptr(v string) *string    { return &v }
func stringPtr(v string) *string { return &v }
