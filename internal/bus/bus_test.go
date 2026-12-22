package bus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"testing"
)

var errBoom = errors.New("boom")

type fakeOutbox struct {
	events             []Event
	listErr, deleteErr error
	deleted            []string
	limit              int
}

func (f *fakeOutbox) Pending(_ context.Context, limit int) ([]Event, error) {
	f.limit = limit
	return slices.Clone(f.events), f.listErr
}

func (f *fakeOutbox) Delete(_ context.Context, e Event) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, e.ID)
	f.events = slices.DeleteFunc(f.events, func(p Event) bool { return p.ID == e.ID })
	return nil
}

// fakePublisher fails the events whose detail is in fail.
type fakePublisher struct {
	fail map[string]bool
	sent []string
}

func (f *fakePublisher) Publish(ctx context.Context, _ string, detail []byte) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("publish without a timeout")
	}
	if f.fail[string(detail)] {
		return errBoom
	}
	f.sent = append(f.sent, string(detail))
	return nil
}

func pending(n int) *fakeOutbox {
	o := &fakeOutbox{}
	for i := range n {
		id := fmt.Sprintf("e%d", i)
		o.events = append(o.events, Event{ID: id, DetailType: "test", Detail: []byte(id)})
	}
	return o
}

func relay(o Outbox, p Publisher) *Relay {
	return &Relay{Outbox: o, Publisher: p, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestFlush(t *testing.T) {
	tests := []struct {
		name      string
		events    int
		fail      []string
		deleteErr error
		sent      []string
		deleted   []string
		wantErr   bool
	}{
		{name: "nothing pending"},
		{name: "all, in order", events: 3, sent: []string{"e0", "e1", "e2"}, deleted: []string{"e0", "e1", "e2"}},
		{name: "a failure keeps the event and goes on", events: 3, fail: []string{"e1"}, sent: []string{"e0", "e2"}, deleted: []string{"e0", "e2"}, wantErr: true},
		{name: "stops after three failures", events: 5, fail: []string{"e0", "e1", "e2"}, wantErr: true},
		{name: "delete failures", events: 5, deleteErr: errBoom, sent: []string{"e0", "e1", "e2"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			outbox, publisher := pending(tt.events), &fakePublisher{fail: map[string]bool{}}
			outbox.deleteErr = tt.deleteErr
			for _, id := range tt.fail {
				publisher.fail[id] = true
			}
			err := relay(outbox, publisher).Flush(t.Context())
			if (err != nil) != tt.wantErr || (tt.wantErr && !errors.Is(err, errBoom)) {
				t.Fatalf("err = %v", err)
			}
			if !slices.Equal(publisher.sent, tt.sent) || !slices.Equal(outbox.deleted, tt.deleted) {
				t.Fatalf("sent %v, deleted %v", publisher.sent, outbox.deleted)
			}
			if len(outbox.events) != tt.events-len(tt.deleted) || outbox.limit != batch {
				t.Fatalf("%d left, limit %d", len(outbox.events), outbox.limit)
			}
		})
	}
}

func TestFlushSendsLeftovers(t *testing.T) {
	outbox, publisher := pending(1), &fakePublisher{fail: map[string]bool{"e0": true}}
	r := relay(outbox, publisher)
	if err := r.Flush(t.Context()); err == nil {
		t.Fatal("want an error while the bus is down")
	}
	publisher.fail = nil
	if err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(publisher.sent, []string{"e0"}) || len(outbox.events) != 0 {
		t.Fatalf("sent %v, left %d", publisher.sent, len(outbox.events))
	}
}

func TestFlushStops(t *testing.T) {
	publisher := &fakePublisher{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := relay(pending(2), publisher).Flush(ctx); !errors.Is(err, context.Canceled) || len(publisher.sent) != 0 {
		t.Fatalf("err = %v, sent %v", err, publisher.sent)
	}
	if err := relay(&fakeOutbox{listErr: errBoom}, publisher).Flush(t.Context()); !errors.Is(err, errBoom) {
		t.Fatalf("list err = %v", err)
	}
}
