// Package awsx holds AWS SDK adapters: client construction and readiness checkers.
package awsx

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
)

// maxAttempts bounds the SDK retryer (exponential backoff with jitter).
const maxAttempts = 3

// Clients bundles the AWS service clients used by the service.
type Clients struct {
	DynamoDB    *dynamodb.Client
	SQS         *sqs.Client
	S3          *s3.Client
	EventBridge *eventbridge.Client // no local override: local runs use a queue instead
}

// NewClients builds the clients, honouring local endpoint overrides.
func NewClients(ctx context.Context, cfg config.Config) (*Clients, error) {
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(cfg.Region), awsconfig.WithRetryMaxAttempts(maxAttempts))
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}
	return &Clients{
		EventBridge: eventbridge.NewFromConfig(awsCfg),
		DynamoDB: dynamodb.NewFromConfig(awsCfg, func(o *dynamodb.Options) {
			if cfg.DynamoDBEndpoint != "" {
				o.BaseEndpoint = aws.String(cfg.DynamoDBEndpoint)
			}
		}),
		SQS: sqs.NewFromConfig(awsCfg, func(o *sqs.Options) {
			if cfg.SQSEndpoint != "" {
				o.BaseEndpoint = aws.String(cfg.SQSEndpoint)
			}
		}),
		S3: s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			if cfg.S3Endpoint != "" {
				o.BaseEndpoint = aws.String(cfg.S3Endpoint)
				o.UsePathStyle = true // local S3 stand-ins have no bucket subdomains
			}
		}),
	}, nil
}

// TableDescriber is the subset of *dynamodb.Client used by DynamoDBChecker.
type TableDescriber interface {
	DescribeTable(ctx context.Context, in *dynamodb.DescribeTableInput, opts ...func(*dynamodb.Options)) (*dynamodb.DescribeTableOutput, error)
}

// DynamoDBChecker verifies the table is reachable.
type DynamoDBChecker struct {
	Client    TableDescriber
	TableName string
}

// Name implements httpapi.Checker.
func (DynamoDBChecker) Name() string { return "dynamodb" }

// Check describes the table.
func (c DynamoDBChecker) Check(ctx context.Context) error {
	if _, err := c.Client.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(c.TableName)}); err != nil {
		return fmt.Errorf("dynamodb describe table: %w", err)
	}
	return nil
}

// QueueAPI is the subset of *sqs.Client used by SQSChecker.
type QueueAPI interface {
	GetQueueUrl(ctx context.Context, in *sqs.GetQueueUrlInput, opts ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error)
	GetQueueAttributes(ctx context.Context, in *sqs.GetQueueAttributesInput, opts ...func(*sqs.Options)) (*sqs.GetQueueAttributesOutput, error)
}

// SQSChecker verifies the queue is reachable. When QueueURL is empty it is
// looked up from QueueName on each check.
type SQSChecker struct {
	Client    QueueAPI
	QueueName string
	QueueURL  string
}

// Name implements httpapi.Checker.
func (SQSChecker) Name() string { return "sqs" }

// Check reads the queue attributes.
func (c SQSChecker) Check(ctx context.Context) error {
	queueURL := c.QueueURL
	if queueURL == "" {
		out, err := c.Client.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String(c.QueueName)})
		if err != nil {
			return fmt.Errorf("sqs get queue url: %w", err)
		}
		if queueURL = aws.ToString(out.QueueUrl); queueURL == "" {
			return errors.New("sqs get queue url: empty url")
		}
	}
	if _, err := c.Client.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{QueueUrl: aws.String(queueURL)}); err != nil {
		return fmt.Errorf("sqs get queue attributes: %w", err)
	}
	return nil
}
