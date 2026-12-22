//go:build integration

package dynamo_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/awsx"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

func TestEnsureTableAddsIndexToAnExistingTable(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "local")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "local")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	clients, err := awsx.NewClients(ctx, config.Config{Region: "us-east-1", DynamoDBEndpoint: "http://localhost:8000"})
	if err != nil {
		t.Fatal(err)
	}
	table := fmt.Sprintf("table-test-%d", time.Now().UnixNano())
	// The table as it was before the index.
	if _, err := clients.DynamoDB.CreateTable(ctx, &dynamodb.CreateTableInput{
		TableName:   aws.String(table),
		BillingMode: types.BillingModePayPerRequest,
		AttributeDefinitions: []types.AttributeDefinition{
			{AttributeName: aws.String(dynamo.AttrPK), AttributeType: types.ScalarAttributeTypeS},
			{AttributeName: aws.String(dynamo.AttrSK), AttributeType: types.ScalarAttributeTypeS},
		},
		KeySchema: []types.KeySchemaElement{
			{AttributeName: aws.String(dynamo.AttrPK), KeyType: types.KeyTypeHash},
			{AttributeName: aws.String(dynamo.AttrSK), KeyType: types.KeyTypeRange},
		},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = clients.DynamoDB.DeleteTable(context.Background(), &dynamodb.DeleteTableInput{TableName: aws.String(table)})
	})

	for range 2 { // the second run finds the index
		if err := dynamo.EnsureTable(ctx, clients.DynamoDB, table); err != nil {
			t.Fatal(err)
		}
	}
	store := dynamo.NewMetrics(clients.DynamoDB, table)
	record(ctx, t, store, event("tel-test-index", telemetry.StatusOK, recent(), 10), false)
	var got []string
	for range 20 {
		if got, err = store.ListAccounts(ctx); err != nil {
			t.Fatal(err)
		}
		if slices.Equal(got, []string{"acct-test"}) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("accounts = %v", got)
}
