package awsx

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

var errDown = errors.New("down")

type fakeTable struct{ err error }

func (f fakeTable) DescribeTable(context.Context, *dynamodb.DescribeTableInput, ...func(*dynamodb.Options)) (*dynamodb.DescribeTableOutput, error) {
	return &dynamodb.DescribeTableOutput{}, f.err
}

type fakeQueue struct {
	url             string
	urlErr, attrErr error
	gotURL          string
}

func (f *fakeQueue) GetQueueUrl(context.Context, *sqs.GetQueueUrlInput, ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) { //nolint:revive // the name is fixed by the SDK
	return &sqs.GetQueueUrlOutput{QueueUrl: aws.String(f.url)}, f.urlErr
}

func (f *fakeQueue) GetQueueAttributes(_ context.Context, in *sqs.GetQueueAttributesInput, _ ...func(*sqs.Options)) (*sqs.GetQueueAttributesOutput, error) {
	f.gotURL = aws.ToString(in.QueueUrl)
	return &sqs.GetQueueAttributesOutput{}, f.attrErr
}

func TestDynamoDBChecker(t *testing.T) {
	for _, want := range []error{nil, errDown} {
		err := DynamoDBChecker{Client: fakeTable{err: want}, TableName: "test-table"}.Check(t.Context())
		if !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
	}
}

func TestSQSChecker(t *testing.T) {
	tests := []struct {
		name       string
		configured string
		fake       fakeQueue
		wantURL    string
		wantErr    bool
	}{
		{name: "looks up the url", fake: fakeQueue{url: "http://q.test/looked-up"}, wantURL: "http://q.test/looked-up"},
		{name: "configured url wins", configured: "http://q.test/set", fake: fakeQueue{urlErr: errDown}, wantURL: "http://q.test/set"},
		{name: "lookup fails", fake: fakeQueue{urlErr: errDown}, wantErr: true},
		{name: "lookup returns nothing", fake: fakeQueue{}, wantErr: true},
		{name: "attributes fail", configured: "http://q.test/set", fake: fakeQueue{attrErr: errDown}, wantURL: "http://q.test/set", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.fake
			err := SQSChecker{Client: &f, QueueName: "q", QueueURL: tt.configured}.Check(t.Context())
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if f.gotURL != tt.wantURL {
				t.Fatalf("url = %q, want %q", f.gotURL, tt.wantURL)
			}
		})
	}
}
