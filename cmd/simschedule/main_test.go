package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

type fakes struct {
	ok                     bool
	reserveErr, publishErr error
	reserved               int
	published              []telemetry.Event
}

func (f *fakes) Reserve(_ context.Context, _ time.Time, n, _ int) (bool, error) {
	f.reserved = n
	return f.ok, f.reserveErr
}

func (f *fakes) Publish(_ context.Context, events []telemetry.Event) error {
	f.published = events
	return f.publishErr
}

func TestRunSlot(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name      string
		fakes     fakes
		outcome   string
		wantErr   bool
		published int
	}{
		{name: "sent", fakes: fakes{ok: true}, outcome: "sent", published: 8},
		{name: "over the cap", outcome: "over_cap"},
		{name: "reserve error", fakes: fakes{ok: true, reserveErr: boom}, outcome: "reserve_failed", wantErr: true},
		{name: "publish error", fakes: fakes{ok: true, publishErr: boom}, outcome: "publish_failed", wantErr: true, published: 8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var log bytes.Buffer
			f := tt.fakes
			s := &scheduled{
				budget: &f, publisher: &f, limit: 100,
				now:    func() time.Time { return time.Date(2026, 1, 2, 1, 7, 0, 0, time.UTC) },
				logger: slog.New(slog.NewJSONHandler(&log, nil)),
			}
			err := s.run(context.Background())
			if (err != nil) != tt.wantErr || len(f.published) != tt.published || f.reserved != 8 {
				t.Fatalf("err %v, %d published, %d reserved", err, len(f.published), f.reserved)
			}
			for _, want := range []string{`"outcome":"` + tt.outcome + `"`, `"slot":"2026-01-02T01:00:00Z"`, `"events":8`} {
				if strings.Count(log.String(), want) != 1 {
					t.Errorf("log %s lacks %s", log.String(), want)
				}
			}
		})
	}
}

func TestRunNeedsOnceOutsideLambda(t *testing.T) {
	err := run(context.Background(), nil, func(string) string { return "" }, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "-once") {
		t.Fatalf("err = %v", err)
	}
}
