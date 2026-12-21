package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

type fakeSQS struct {
	mu      sync.Mutex
	lookups int
	calls   [][]types.SendMessageBatchRequestEntry

	urlErr  error
	sendErr error
	// fail tells which event IDs fail in the given call (1-based).
	fail        func(call int, eventID string) bool
	senderFault bool
	onSend      func()
}

//nolint:revive // the name is the SDK's
func (f *fakeSQS) GetQueueUrl(_ context.Context, _ *sqs.GetQueueUrlInput, _ ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	if f.urlErr != nil {
		return nil, f.urlErr
	}
	return &sqs.GetQueueUrlOutput{QueueUrl: aws.String("http://queue.test/q")}, nil
}

func (f *fakeSQS) SendMessageBatch(_ context.Context, in *sqs.SendMessageBatchInput, _ ...func(*sqs.Options)) (*sqs.SendMessageBatchOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, in.Entries)
	if f.onSend != nil {
		f.onSend()
	}
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	out := &sqs.SendMessageBatchOutput{}
	for _, entry := range in.Entries {
		var e telemetry.Event
		if err := json.Unmarshal([]byte(aws.ToString(entry.MessageBody)), &e); err != nil {
			return nil, err
		}
		if f.fail != nil && f.fail(len(f.calls), e.EventID) {
			out.Failed = append(out.Failed, types.BatchResultErrorEntry{
				Id: entry.Id, Code: aws.String("InternalError"), SenderFault: f.senderFault,
			})
		}
	}
	return out, nil
}

func events(n int) []telemetry.Event {
	out := make([]telemetry.Event, n)
	for i := range out {
		out[i] = telemetry.Event{EventID: fmt.Sprintf("e%d", i), AccountID: fmt.Sprintf("acct-%d", i)}
	}
	return out
}

func newTestSQS(f *fakeSQS) *SQS {
	q := NewSQS(f, "q", "")
	q.backoff = time.Millisecond
	return q
}

func sizes(calls [][]types.SendMessageBatchRequestEntry) []int {
	out := make([]int, len(calls))
	for i, c := range calls {
		out[i] = len(c)
	}
	return out
}

func TestPublish(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name    string
		fake    *fakeSQS
		n       int
		calls   []int // entries per SendMessageBatch call
		wantErr string
	}{
		{name: "nothing to send", fake: &fakeSQS{}, n: 0, calls: []int{}},
		{name: "chunks of ten", fake: &fakeSQS{}, n: 25, calls: []int{10, 10, 5}},
		{
			name:  "failed entries are retried",
			fake:  &fakeSQS{fail: func(call int, id string) bool { return call == 1 && (id == "e1" || id == "e3") }},
			n:     12,
			calls: []int{10, 2, 2},
		},
		{
			name:    "permanent failure stops",
			fake:    &fakeSQS{fail: func(_ int, id string) bool { return id == "e1" }},
			n:       25,
			calls:   []int{10, 1, 1},
			wantErr: "1 entries failed after 3 attempts",
		},
		{
			name:    "sender fault is not retried",
			fake:    &fakeSQS{senderFault: true, fail: func(_ int, id string) bool { return id == "e1" }},
			n:       3,
			calls:   []int{3},
			wantErr: "after 1 attempts",
		},
		{name: "send error", fake: &fakeSQS{sendErr: boom}, n: 25, calls: []int{10}, wantErr: "boom"},
		{name: "queue url error", fake: &fakeSQS{urlErr: boom}, n: 1, calls: []int{}, wantErr: "boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := newTestSQS(tt.fake).Publish(context.Background(), events(tt.n))
			if tt.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if got := sizes(tt.fake.calls); !slices.Equal(got, tt.calls) {
				t.Fatalf("calls = %v, want %v", got, tt.calls)
			}
		})
	}
}

func TestPublishMessage(t *testing.T) {
	f := &fakeSQS{}
	in := telemetry.Event{EventID: "e1", AccountID: "acct-1", Endpoint: "/a\uFFFF\uFFFE"}
	if err := newTestSQS(f).Publish(context.Background(), []telemetry.Event{in}); err != nil {
		t.Fatal(err)
	}
	entry := f.calls[0][0]
	if got := aws.ToString(entry.MessageAttributes["account_id"].StringValue); got != "acct-1" {
		t.Fatalf("account_id attribute = %q", got)
	}
	body := aws.ToString(entry.MessageBody)
	if strings.ContainsAny(body, "\uFFFE\uFFFF") {
		t.Fatalf("body has characters SQS refuses: %q", body)
	}
	var got telemetry.Event
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got != in {
		t.Fatalf("body = %+v, want %+v", got, in)
	}
}

func TestPublishCancelledDuringRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &fakeSQS{fail: func(int, string) bool { return true }, onSend: cancel}
	q := newTestSQS(f)
	q.backoff = time.Hour
	if err := q.Publish(ctx, events(1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(f.calls))
	}
}

func TestQueueURL(t *testing.T) {
	t.Run("looked up once", func(t *testing.T) {
		f := &fakeSQS{}
		q := newTestSQS(f)
		for range 3 {
			if err := q.Publish(context.Background(), events(1)); err != nil {
				t.Fatal(err)
			}
		}
		if f.lookups != 1 {
			t.Fatalf("lookups = %d, want 1", f.lookups)
		}
	})
	t.Run("a failed lookup is not cached", func(t *testing.T) {
		f := &fakeSQS{urlErr: errors.New("boom")}
		q := newTestSQS(f)
		if q.Publish(context.Background(), events(1)) == nil {
			t.Fatal("want an error")
		}
		f.urlErr = nil
		if err := q.Publish(context.Background(), events(1)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("configured url needs no lookup", func(t *testing.T) {
		f := &fakeSQS{}
		if err := NewSQS(f, "q", "http://queue.test/q").Publish(context.Background(), events(1)); err != nil {
			t.Fatal(err)
		}
		if f.lookups != 0 {
			t.Fatalf("lookups = %d, want 0", f.lookups)
		}
	})
	t.Run("concurrent first use", func(t *testing.T) {
		q := newTestSQS(&fakeSQS{})
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if err := q.Publish(context.Background(), events(1)); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	})
}
