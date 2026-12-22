package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/ingest"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/simulator"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

const (
	// tick is how often a paced run sends what became due.
	tick = 100 * time.Millisecond
	// grace is how long after its end a paced run may still send its last tick.
	grace = 5 * tick
)

// source yields the events of consecutive minutes, in time order, up to until
// if that is set.
type source struct {
	cfg           simulator.Config
	minute, until time.Time
	buf           []telemetry.Event
}

func (s *source) peek() (telemetry.Event, bool) {
	for len(s.buf) == 0 {
		if !s.until.IsZero() && !s.minute.Before(s.until) {
			return telemetry.Event{}, false
		}
		s.buf = s.cfg.Minute(s.minute)
		s.minute = s.minute.Add(time.Minute)
	}
	return s.buf[0], true
}

func (s *source) take() { s.buf = s.buf[1:] }

// backfill emits every event of src in full batches.
func backfill(src *source, limit int, emit func([]telemetry.Event) bool) {
	for limit > 0 {
		var batch []telemetry.Event
		for len(batch) < min(telemetry.MaxBatchSize, limit) {
			e, ok := src.peek()
			if !ok {
				break
			}
			batch = append(batch, e)
			src.take()
		}
		limit -= len(batch)
		if len(batch) == 0 || !emit(batch) {
			return
		}
	}
}

// pace emits events as they become due: at their own time, or, with a rate, that
// many a second stamped as they are sent. It keeps no queue: while emit blocks
// nothing is generated, and what is still unsent at the end is dropped.
func pace(ctx context.Context, p plan, start time.Time, c clock, emit func([]telemetry.Event) bool) {
	src := &source{cfg: p.cfg, minute: start.UTC().Truncate(time.Minute)}
	var end time.Time
	if p.duration > 0 {
		end = start.Add(p.duration)
	}
	n := 0
	for now := start; ctx.Err() == nil && n < p.limit && (end.IsZero() || now.Before(end.Add(grace))); {
		var batch []telemetry.Event
		for len(batch) < telemetry.MaxBatchSize && n < p.limit {
			e, _ := src.peek() // never ends without until
			var due time.Time
			if p.rate > 0 {
				due = start.Add(time.Duration(n) * time.Second / time.Duration(p.rate))
			} else {
				due, _ = e.Time() // generated, so it parses
				if due.Before(start) {
					src.take() // the part of the first minute already past
					continue
				}
			}
			if due.After(now) || (!end.IsZero() && !due.Before(end)) {
				break
			}
			if p.rate > 0 {
				e.OccurredAt = now.UTC().Format(time.RFC3339Nano)
			}
			batch = append(batch, e)
			src.take()
			n++
		}
		switch {
		case len(batch) > 0:
			if !emit(batch) {
				return
			}
		case !end.IsZero() && !now.Before(end):
			return
		default:
			c.sleep(ctx, tick)
		}
		now = c.now()
	}
}

// results counts what happened to the events.
type results struct {
	mu                     sync.Mutex
	sent, accepted, failed int
	latencies              []time.Duration
	err                    error // of the first failed request
}

// execute sends the planned events over a fixed number of workers and prints the
// summary, also when interrupted.
func (p plan) execute(ctx context.Context, client *ingest.Client, out io.Writer, c clock) error {
	var r results
	client.Observe = func(d time.Duration) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.latencies = append(r.latencies, d)
	}
	// abort also ends the run when the API rejects it.
	sendCtx, abort := context.WithCancel(ctx)
	defer abort()

	batches := make(chan []telemetry.Event)
	var wg sync.WaitGroup
	for range concurrency {
		wg.Go(func() {
			for batch := range batches {
				reply, err := client.Send(sendCtx, batch)
				r.mu.Lock()
				r.sent += len(batch)
				switch {
				case err == nil:
					r.accepted += len(batch)
				case sendCtx.Err() == nil || reply.Rejected():
					r.failed += len(batch)
					if r.err == nil {
						r.err = err
					}
				} // otherwise cut short: neither accepted nor failed
				r.mu.Unlock()
				if reply.Rejected() {
					abort() // the next requests would be refused too
				}
			}
		})
	}
	emit := func(batch []telemetry.Event) bool {
		if sendCtx.Err() != nil {
			return false
		}
		select {
		case batches <- batch:
			return true
		case <-sendCtx.Done():
			return false
		}
	}

	start := c.now()
	if p.paced {
		pace(sendCtx, p, start, c, emit)
	} else {
		backfill(&source{cfg: p.cfg, minute: p.from, until: p.until}, p.limit, emit)
	}
	close(batches)
	wg.Wait()

	if err := p.summarize(out, &r, c.now().Sub(start), ctx.Err() != nil); err != nil {
		return err
	}
	if r.failed > 0 {
		return fmt.Errorf("%d events in failed requests, the first: %w", r.failed, r.err)
	}
	return nil
}

// summarize prints the one-line summary of a run.
func (p plan) summarize(out io.Writer, r *results, elapsed time.Duration, interrupted bool) error {
	affected := p.cfg.Affected()
	if affected == "" {
		affected = "none"
	}
	rate := 0.0
	if elapsed > 0 {
		rate = float64(r.accepted) / elapsed.Seconds()
	}
	var line strings.Builder
	fmt.Fprintf(&line, "scenario=%s run=%s accounts=%s..%s affected=%s sent=%d accepted=%d failed=%d elapsed=%s rate=%.1f/s",
		p.cfg.Scenario, p.cfg.RunID, p.cfg.Account(1), p.cfg.Account(p.cfg.Accounts), affected,
		r.sent, r.accepted, r.failed, elapsed.Round(time.Millisecond), rate)
	if p.cfg.Scenario == simulator.Load && len(r.latencies) > 0 {
		slices.Sort(r.latencies)
		// Nearest rank.
		pct := func(n int) time.Duration {
			return r.latencies[(len(r.latencies)*n+99)/100-1].Round(100 * time.Microsecond)
		}
		fmt.Fprintf(&line, " p50=%s p95=%s", pct(50), pct(95))
	}
	switch {
	case interrupted:
		line.WriteString(" (interrupted)")
	case p.cfg.Scenario == simulator.Normal && p.paced && p.duration == 0 && r.sent >= p.limit:
		line.WriteString(" (stopped at -max-events)")
	}
	_, err := fmt.Fprintln(out, line.String())
	return err
}
