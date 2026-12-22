package rules

import (
	"fmt"
	"strconv"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
)

// State is the outcome of a rule.
type State string

// The states. Insufficient data is not healthy: it says nothing about whether a
// problem is over.
const (
	Breached     State = "breached"
	Healthy      State = "healthy"
	Insufficient State = "insufficient_data"
)

// maxSummaryLen is the limit of the contract's summary, in characters.
const maxSummaryLen = 1000

// Result is the outcome of one rule for one account.
type Result struct {
	Rule  Rule
	State State
	// Value is what was observed, in the unit of the threshold; 0 when there was
	// nothing to measure.
	Value   float64
	Summary string
}

// Evaluate judges every rule against an account at now, returning one result
// per rule in the same order. Windows cover complete minutes only, so minutes
// must reach MaxWindow(rules) back from the start of the current minute. The
// inputs are not modified.
func Evaluate(rules []Rule, account metrics.Account, minutes []metrics.Minute, now time.Time) []Result {
	end := now.UTC().Truncate(time.Minute)
	results := make([]Result, len(rules))
	for i, r := range rules {
		res := Result{Rule: r, State: Insufficient}
		var text string
		switch r.Type {
		case ErrorRate, LatencyP95:
			w := metrics.Aggregate(minutes, end.Add(-time.Duration(r.WindowMinutes)*time.Minute), end)
			text = evaluateWindow(&res, w)
		case Inactivity:
			text = evaluateSilence(&res, account, now)
		default:
			text = "unknown rule type"
		}
		res.Summary = truncate(fmt.Sprintf("account %s: %s", account.AccountID, text), maxSummaryLen)
		results[i] = res
	}
	return results
}

// evaluateWindow sets the state and value of a windowed rule and describes them.
func evaluateWindow(res *Result, w metrics.Window) string {
	r := res.Rule
	name, count, unit := "error rate", w.Total, "events"
	if r.Type == LatencyP95 {
		name, count, unit = "p95 latency", w.LatencyCount, "latency samples"
		p95, _ := metrics.P95(w.Latency)
		res.Value = float64(p95)
	} else {
		res.Value = w.ErrorRate
	}
	span := "over the last " + plural(r.WindowMinutes, "minute")
	if count < r.MinEvents {
		return fmt.Sprintf("not enough data for %s %s (%d %s, need %d)", name, span, count, unit, r.MinEvents)
	}
	res.State = stateOf(res.Value > r.Threshold)
	if r.Type == LatencyP95 {
		return fmt.Sprintf("%s %.0f ms %s (threshold %s ms)", name, res.Value, span, number(r.Threshold))
	}
	return fmt.Sprintf("%s %.1f%% %s (threshold %s%%)", name, res.Value*100, span, number(r.Threshold*100))
}

// evaluateSilence is evaluateWindow for the inactivity rule.
func evaluateSilence(res *Result, account metrics.Account, now time.Time) string {
	r := res.Rule
	idle, ok := metrics.Inactivity(account.LastSeenAt, now)
	if !ok {
		return "not enough data for inactivity (never seen)"
	}
	res.Value = idle.Minutes()
	if account.EventsTotal < r.MinEvents {
		return fmt.Sprintf("not enough data for inactivity (%d events in total, need %d)", account.EventsTotal, r.MinEvents)
	}
	res.State = stateOf(idle >= time.Duration(r.Threshold)*time.Minute)
	return fmt.Sprintf("silent for %s (threshold %s)",
		plural(int(idle/time.Minute), "minute"), plural(int(r.Threshold), "minute"))
}

func stateOf(breached bool) State {
	if breached {
		return Breached
	}
	return Healthy
}

// number formats a threshold without trailing zeros or float noise.
func number(v float64) string { return strconv.FormatFloat(v, 'g', 6, 64) }

func plural(n int, unit string) string {
	if n != 1 {
		unit += "s"
	}
	return strconv.Itoa(n) + " " + unit
}

// truncate cuts s to at most n characters.
func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
