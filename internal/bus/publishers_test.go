package bus

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

type fakeEventBridge struct {
	out *eventbridge.PutEventsOutput
	err error
	in  *eventbridge.PutEventsInput
}

func (f *fakeEventBridge) PutEvents(_ context.Context, in *eventbridge.PutEventsInput, _ ...func(*eventbridge.Options)) (*eventbridge.PutEventsOutput, error) {
	f.in = in
	return f.out, f.err
}

func TestEventBridgePublish(t *testing.T) {
	ok := &eventbridge.PutEventsOutput{}
	rejected := &eventbridge.PutEventsOutput{FailedEntryCount: 1, Entries: []types.PutEventsResultEntry{{
		ErrorCode: aws.String("ThrottlingException"), ErrorMessage: aws.String("slow down"),
	}}}
	tests := []struct {
		name    string
		api     fakeEventBridge
		wantErr string
	}{
		{name: "accepted", api: fakeEventBridge{out: ok}},
		{name: "call fails", api: fakeEventBridge{err: errBoom}, wantErr: "boom"},
		{name: "entry rejected", api: fakeEventBridge{out: rejected}, wantErr: "ThrottlingException"},
		{name: "rejected without reason", api: fakeEventBridge{out: &eventbridge.PutEventsOutput{FailedEntryCount: 1}}, wantErr: "no reason"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &EventBridge{Client: &tt.api, BusName: "test-bus"}
			err := p.Publish(t.Context(), "test.type", []byte(`{}`))
			if (tt.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("err = %v", err)
			}
			e := tt.api.in.Entries[0]
			if aws.ToString(e.EventBusName) != "test-bus" || aws.ToString(e.Source) != Source ||
				aws.ToString(e.DetailType) != "test.type" || aws.ToString(e.Detail) != "{}" {
				t.Fatalf("entry %+v", e)
			}
		})
	}
}

type fakeSQS struct {
	urlErr, sendErr error
	body            string
}

func (f *fakeSQS) GetQueueUrl(context.Context, *sqs.GetQueueUrlInput, ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) { //nolint:revive // the SDK's method name
	return &sqs.GetQueueUrlOutput{QueueUrl: aws.String("http://localhost/q")}, f.urlErr
}

func (f *fakeSQS) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	f.body = aws.ToString(in.MessageBody)
	return &sqs.SendMessageOutput{}, f.sendErr
}

func TestLocalQueuePublish(t *testing.T) {
	api := &fakeSQS{}
	p := &LocalQueue{Client: api, QueueName: "q", Region: "us-east-1"}
	if err := p.Publish(t.Context(), "test.type", []byte(`{"event_id":"e"}`)); err != nil {
		t.Fatal(err)
	}
	var got Envelope
	if err := json.Unmarshal([]byte(api.body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != "0" || got.ID == "" || got.Source != Source || got.DetailType != "test.type" ||
		got.Time == "" || string(got.Detail) != `{"event_id":"e"}` {
		t.Fatalf("envelope %+v", got)
	}
	for _, failing := range []*fakeSQS{{urlErr: errBoom}, {sendErr: errBoom}} {
		p.Client = failing
		if err := p.Publish(t.Context(), "test.type", []byte(`{}`)); !errors.Is(err, errBoom) {
			t.Fatalf("err = %v", err)
		}
	}
}
