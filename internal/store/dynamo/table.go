// Package dynamo is the DynamoDB adapter.
package dynamo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Key and TTL attribute names of the single table, and its one index.
const (
	AttrPK  = "pk"
	AttrSK  = "sk"
	AttrTTL = "expires_at"

	IndexGSI1  = "gsi1" // sparse, KEYS_ONLY
	AttrGSI1PK = "gsi1pk"
	AttrGSI1SK = "gsi1sk"
)

// The bounded wait for an index that is being added to an existing table.
const (
	indexPolls        = 60
	indexPollInterval = 500 * time.Millisecond
)

// TableAPI is the subset of *dynamodb.Client used by EnsureTable.
type TableAPI interface {
	CreateTable(ctx context.Context, in *dynamodb.CreateTableInput, opts ...func(*dynamodb.Options)) (*dynamodb.CreateTableOutput, error)
	DescribeTable(ctx context.Context, in *dynamodb.DescribeTableInput, opts ...func(*dynamodb.Options)) (*dynamodb.DescribeTableOutput, error)
	UpdateTable(ctx context.Context, in *dynamodb.UpdateTableInput, opts ...func(*dynamodb.Options)) (*dynamodb.UpdateTableOutput, error)
	UpdateTimeToLive(ctx context.Context, in *dynamodb.UpdateTimeToLiveInput, opts ...func(*dynamodb.Options)) (*dynamodb.UpdateTimeToLiveOutput, error)
}

// EnsureTable creates the table if missing, adds the index to a table that
// lacks it and enables TTL. It is for LOCAL setup and integration tests only;
// Terraform owns the real table. TTL errors (unsupported by some local
// emulators) are only logged.
func EnsureTable(ctx context.Context, client TableAPI, name string) error {
	_, err := client.CreateTable(ctx, &dynamodb.CreateTableInput{
		TableName:   aws.String(name),
		BillingMode: types.BillingModePayPerRequest,
		AttributeDefinitions: []types.AttributeDefinition{
			stringAttribute(AttrPK), stringAttribute(AttrSK),
			stringAttribute(AttrGSI1PK), stringAttribute(AttrGSI1SK),
		},
		KeySchema: keySchema(AttrPK, AttrSK),
		GlobalSecondaryIndexes: []types.GlobalSecondaryIndex{{
			IndexName:  aws.String(IndexGSI1),
			KeySchema:  keySchema(AttrGSI1PK, AttrGSI1SK),
			Projection: &types.Projection{ProjectionType: types.ProjectionTypeKeysOnly},
		}},
	})
	var inUse *types.ResourceInUseException
	switch {
	case errors.As(err, &inUse):
		if err := ensureIndex(ctx, client, name); err != nil {
			return err
		}
	case err != nil:
		return fmt.Errorf("create table %s: %w", name, err)
	}
	_, err = client.UpdateTimeToLive(ctx, &dynamodb.UpdateTimeToLiveInput{
		TableName: aws.String(name),
		TimeToLiveSpecification: &types.TimeToLiveSpecification{
			AttributeName: aws.String(AttrTTL),
			Enabled:       aws.Bool(true),
		},
	})
	if err != nil && !strings.Contains(err.Error(), "already enabled") {
		slog.Warn("could not enable ttl", "table", name, "error", err.Error())
	}
	return nil
}

// ensureIndex adds the index to an existing table and waits until it can be
// queried.
func ensureIndex(ctx context.Context, client TableAPI, name string) error {
	status, err := indexStatus(ctx, client, name)
	if err != nil {
		return err
	}
	if status == "" {
		_, updateErr := client.UpdateTable(ctx, &dynamodb.UpdateTableInput{
			TableName: aws.String(name),
			AttributeDefinitions: []types.AttributeDefinition{
				stringAttribute(AttrGSI1PK), stringAttribute(AttrGSI1SK),
			},
			GlobalSecondaryIndexUpdates: []types.GlobalSecondaryIndexUpdate{{
				Create: &types.CreateGlobalSecondaryIndexAction{
					IndexName:  aws.String(IndexGSI1),
					KeySchema:  keySchema(AttrGSI1PK, AttrGSI1SK),
					Projection: &types.Projection{ProjectionType: types.ProjectionTypeKeysOnly},
				},
			}},
		})
		if updateErr != nil {
			// `make dev` and `make worker` may set up at the same time: an
			// error is fine if the other one added the index.
			if status, err = indexStatus(ctx, client, name); err != nil || status == "" {
				return fmt.Errorf("add index to %s: %w", name, updateErr)
			}
		}
	}
	for range indexPolls {
		if status == types.IndexStatusActive {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for the index of %s: %w", name, ctx.Err())
		case <-time.After(indexPollInterval):
		}
		if status, err = indexStatus(ctx, client, name); err != nil {
			return err
		}
	}
	return fmt.Errorf("index of %s is not active after %s", name, indexPolls*indexPollInterval)
}

// indexStatus is empty when the table has no index.
func indexStatus(ctx context.Context, client TableAPI, name string) (types.IndexStatus, error) {
	out, err := client.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(name)})
	if err != nil {
		return "", fmt.Errorf("describe table %s: %w", name, err)
	}
	if out.Table != nil {
		for _, index := range out.Table.GlobalSecondaryIndexes {
			if aws.ToString(index.IndexName) == IndexGSI1 {
				return index.IndexStatus, nil
			}
		}
	}
	return "", nil
}

func stringAttribute(name string) types.AttributeDefinition {
	return types.AttributeDefinition{AttributeName: aws.String(name), AttributeType: types.ScalarAttributeTypeS}
}

func keySchema(hash, sort string) []types.KeySchemaElement {
	return []types.KeySchemaElement{
		{AttributeName: aws.String(hash), KeyType: types.KeyTypeHash},
		{AttributeName: aws.String(sort), KeyType: types.KeyTypeRange},
	}
}
