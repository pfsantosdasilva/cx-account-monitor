// Command simulator sends synthetic telemetry to POST /v1/events in one of four
// scenarios. The bearer token is read from INGEST_TOKEN, never from a flag, and
// is never printed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/ingest"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/simulator"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

const (
	concurrency = 8 // requests in flight at most

	// spikeFor and silentFor are how long before now the anomaly starts. Both
	// follow the default rules: a 5-minute window and 15 minutes of silence.
	spikeFor  = 5 * time.Minute
	silentFor = 15 * time.Minute

	maxAccounts  = 1000
	maxPerMinute = 6000
	maxMinutes   = 24 * 60
	maxRate      = 1000
	maxDuration  = time.Hour
)

const usage = `Usage: simulator [flags]

Scenarios:
  normal  healthy traffic of every account
  spike   the first account fails and slows down in the last 5 complete minutes
  silent  the first account stops sending 15 minutes ago
  load    healthy traffic at -rate events per second for -duration

normal, spike and silent send the last -minutes complete minutes at once. Only
normal can also run -live, in real time, until -duration ends or Ctrl+C.

Flags:
`

type options struct {
	scenario  string
	url       string
	run       string
	prefix    string
	accounts  int
	perMinute int
	minutes   int
	rate      int
	maxEvents int
	live      bool
	duration  time.Duration
}

// clock is the time of a run, replaced in tests.
type clock struct {
	now   func() time.Time
	sleep func(context.Context, time.Duration)
}

func realClock() clock {
	return clock{now: time.Now, sleep: func(ctx context.Context, d time.Duration) {
		select {
		case <-ctx.Done():
		case <-time.After(d):
		}
	}}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // a second signal ends the process
	err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, realClock())
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "simulator:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, out io.Writer, c clock) error {
	now := c.now().UTC()
	p, err := parse(args, now, out)
	if err != nil {
		return err
	}
	token := strings.TrimSpace(getenv("INGEST_TOKEN"))
	if token == "" {
		return errors.New("INGEST_TOKEN is not set")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = concurrency
	defer transport.CloseIdleConnections()
	client := &ingest.Client{
		HTTP:    &http.Client{Timeout: ingest.RequestTimeout, Transport: transport},
		BaseURL: p.url,
		Token:   token,
	}
	return p.execute(ctx, client, out, c)
}

// plan is a checked run.
type plan struct {
	url   string
	cfg   simulator.Config
	paced bool // in real time rather than all at once
	// limit is the most events to send.
	limit int
	// from and until are the minutes of a backfill; a paced run lasts duration,
	// or until interrupted if that is 0.
	from, until time.Time
	rate        int
	duration    time.Duration
}

// parse checks the flags and computes what would be sent, refusing more than
// -max-events: every event costs money once the service runs on AWS.
func parse(args []string, now time.Time, out io.Writer) (plan, error) {
	var o options
	fs := flag.NewFlagSet("simulator", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() {
		_, _ = io.WriteString(out, usage)
		fs.PrintDefaults()
	}
	fs.StringVar(&o.scenario, "scenario", string(simulator.Normal), "normal, spike, silent or load")
	fs.StringVar(&o.url, "url", "http://127.0.0.1:8080", "API base URL")
	fs.StringVar(&o.run, "run", "", "run id; the same one repeats the event ids (default: a new one)")
	fs.StringVar(&o.prefix, "prefix", "acct-sim-", "account id prefix")
	fs.IntVar(&o.accounts, "accounts", 5, "number of accounts")
	fs.IntVar(&o.perMinute, "per-minute", 10, "events per account and minute (not for load)")
	fs.IntVar(&o.minutes, "minutes", 0, "complete minutes to send (default: normal 10, spike 10, silent 20)")
	fs.BoolVar(&o.live, "live", false, "send in real time (normal only)")
	fs.DurationVar(&o.duration, "duration", 0, "how long to run: load (default 30s) or -live (default until Ctrl+C)")
	fs.IntVar(&o.rate, "rate", 50, "events per second (load only)")
	fs.IntVar(&o.maxEvents, "max-events", 10000, "refuse to send more events than this")
	if err := fs.Parse(args); err != nil {
		return plan{}, err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	scenario := simulator.Scenario(o.scenario)
	backfill := scenario != simulator.Load && !o.live
	switch {
	case fs.NArg() > 0:
		return plan{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case scenario != simulator.Normal && scenario != simulator.Spike && scenario != simulator.Silent && scenario != simulator.Load:
		return plan{}, fmt.Errorf("-scenario must be normal, spike, silent or load, not %q", o.scenario)
	case o.live && scenario != simulator.Normal:
		return plan{}, errors.New("-live is only for the normal scenario")
	case set["minutes"] && !backfill:
		return plan{}, errors.New("-minutes is not used by load or -live; use -duration")
	case set["duration"] && backfill:
		return plan{}, errors.New("-duration is only for load and -live")
	case set["rate"] && scenario != simulator.Load:
		return plan{}, errors.New("-rate is only for load")
	case set["per-minute"] && scenario == simulator.Load:
		return plan{}, errors.New("-per-minute is not used by load; use -rate")
	case set["duration"] && (o.duration < time.Second || o.duration > maxDuration):
		return plan{}, fmt.Errorf("-duration must be from 1s to %s", maxDuration)
	case o.accounts < 1 || o.accounts > maxAccounts:
		return plan{}, fmt.Errorf("-accounts must be from 1 to %d", maxAccounts)
	case o.perMinute < 1 || o.perMinute > maxPerMinute:
		return plan{}, fmt.Errorf("-per-minute must be from 1 to %d", maxPerMinute)
	case o.rate < 1 || o.rate > maxRate:
		return plan{}, fmt.Errorf("-rate must be from 1 to %d", maxRate)
	case o.maxEvents < 1:
		return plan{}, errors.New("-max-events must be at least 1")
	}
	if o.run == "" {
		o.run = strconv.FormatInt(now.UnixNano(), 36)
	}

	p := plan{
		url:   o.url,
		cfg:   simulator.Config{Scenario: scenario, RunID: o.run, Prefix: o.prefix, Accounts: o.accounts, PerMinute: o.perMinute},
		paced: !backfill,
	}
	// The longest account id stands for all of them.
	probe := telemetry.Event{
		EventID: "probe", AccountID: p.cfg.Account(o.accounts),
		Type: telemetry.TypeLogin, Status: telemetry.StatusOK, OccurredAt: now.Format(time.RFC3339),
	}
	if err := probe.Validate(now); err != nil {
		return plan{}, fmt.Errorf("-prefix %q: %w", o.prefix, err)
	}

	var planned int
	switch {
	case scenario == simulator.Load:
		if o.duration == 0 {
			o.duration = 30 * time.Second
		}
		p.rate, p.duration = o.rate, o.duration
		p.cfg.PerMinute = (o.rate*60 + o.accounts - 1) / o.accounts
		planned = int(int64(o.rate) * int64(o.duration) / int64(time.Second))
	case o.live:
		p.duration = o.duration
		perAccount := (int64(o.perMinute)*int64(o.duration) + int64(time.Minute) - 1) / int64(time.Minute)
		planned = o.accounts * int(perAccount) // 0 without -duration: unknown
	default:
		minutes, err := backfillMinutes(o, scenario, set["minutes"])
		if err != nil {
			return plan{}, err
		}
		p.until = now.Truncate(time.Minute)
		p.from = p.until.Add(-time.Duration(minutes) * time.Minute)
		planned = o.accounts * o.perMinute * minutes
		switch scenario {
		case simulator.Spike:
			p.cfg.AnomalyFrom = p.until.Add(-spikeFor)
		case simulator.Silent:
			p.cfg.AnomalyFrom = p.until.Add(-silentFor)
			planned -= o.perMinute * int(silentFor/time.Minute)
		}
	}
	if planned > o.maxEvents {
		return plan{}, fmt.Errorf("this run would send %d events, over -max-events %d", planned, o.maxEvents)
	}
	p.limit = planned
	if planned == 0 {
		p.limit = o.maxEvents
	}
	return p, nil
}

// backfillMinutes is -minutes or its default, refused when too short for the
// scenario to show under the default rules.
func backfillMinutes(o options, scenario simulator.Scenario, set bool) (int, error) {
	def, least := 10, 5 // one rule window
	switch scenario {
	case simulator.Spike:
		least = 6 // and something normal before the spike
		if o.perMinute < 5 {
			return 0, errors.New("-per-minute must be at least 5 for a spike to have enough events to be judged")
		}
	case simulator.Silent:
		// 20 events before the silence, or the account is never judged.
		def, least = 20, int(silentFor/time.Minute)+(20+o.perMinute-1)/o.perMinute
	}
	minutes := def
	if set {
		minutes = o.minutes
	}
	if minutes < least || minutes > maxMinutes {
		return 0, fmt.Errorf("-minutes must be from %d to %d for %s with %d events per minute", least, maxMinutes, scenario, o.perMinute)
	}
	return minutes, nil
}
