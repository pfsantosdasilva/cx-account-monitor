// Package rules holds the alert rules and evaluates them against the metrics of
// an account. It does no I/O.
package rules

import (
	"bytes"
	_ "embed" // for the default rules
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"time"
)

// Type is what a rule measures.
type Type string

// The rule types, each with the unit of its threshold.
const (
	// ErrorRate is errors / events in the window; the threshold is a fraction
	// in (0,1).
	ErrorRate Type = "error_rate"
	// LatencyP95 is the p95 latency in the window; the threshold is in
	// milliseconds. p95 is a bucket upper bound, so thresholds work best on a
	// value of metrics.LatencyBoundsMS.
	LatencyP95 Type = "latency_p95"
	// Inactivity is the time since the account was last seen; the threshold is
	// in whole minutes. It has no window.
	Inactivity Type = "inactivity"
)

// Severity is the severity of the incident a rule opens, as in the
// incident.detected contract.
type Severity string

// The severities of the contract.
const (
	Low      Severity = "low"
	Medium   Severity = "medium"
	High     Severity = "high"
	Critical Severity = "critical"
)

// Rule is one alert rule.
type Rule struct {
	// ID is a stable slug: it identifies the incidents of the rule.
	ID        string
	Type      Type
	Threshold float64 // unit depends on Type
	// WindowMinutes is how many complete minutes are measured; 0 for inactivity.
	WindowMinutes int
	// MinEvents is the data needed to judge: events in the window (error_rate),
	// events with a latency in the window (latency_p95) or events in the
	// account's lifetime (inactivity).
	MinEvents int
	Severity  Severity
}

const (
	maxRules         = 20
	maxWindowMinutes = 60
	// latencyLimitMS is the largest value metrics.Percentile returns; a breach
	// is strictly greater, so a threshold from here on could never fire.
	latencyLimitMS = 10000
	// maxSilenceMinutes is 7 days: an account summary expires after 8, and an
	// expired account can no longer be measured.
	maxSilenceMinutes = 7 * 24 * 60
)

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

//go:embed default.json
var defaultJSON []byte

// Default returns the built-in rules.
func Default() ([]Rule, error) { return Parse(defaultJSON) }

// ruleJSON tells an absent field from a zero one.
type ruleJSON struct {
	ID            string   `json:"id"`
	Type          Type     `json:"type"`
	Threshold     *float64 `json:"threshold"`
	WindowMinutes *int     `json:"window_minutes"`
	MinEvents     *int     `json:"min_events"`
	Severity      Severity `json:"severity"`
}

// Parse reads rules from a {"rules":[...]} document. It is strict, and reports
// every invalid rule at once.
func Parse(data []byte) ([]Rule, error) {
	var doc struct {
		Rules []ruleJSON `json:"rules"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parsing rules: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("parsing rules: unexpected data after the document")
	}
	if n := len(doc.Rules); n == 0 || n > maxRules {
		return nil, fmt.Errorf("parsing rules: need 1 to %d rules, got %d", maxRules, n)
	}
	var errs []error
	out := make([]Rule, 0, len(doc.Rules))
	seen := map[string]bool{}
	for i, r := range doc.Rules {
		fail := func(format string, args ...any) {
			errs = append(errs, fmt.Errorf("rule %d (%q): "+format, append([]any{i + 1, r.ID}, args...)...))
		}
		if !idRe.MatchString(r.ID) {
			fail("id must match %s", idRe)
		}
		if seen[r.ID] {
			fail("duplicate id")
		}
		seen[r.ID] = true
		out = append(out, r.check(fail))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}

// check validates everything but the id, reporting problems to fail.
func (r ruleJSON) check(fail func(string, ...any)) Rule {
	rule := Rule{ID: r.ID, Type: r.Type, Severity: r.Severity}
	if r.Threshold != nil {
		rule.Threshold = *r.Threshold
	}
	if r.WindowMinutes != nil {
		rule.WindowMinutes = *r.WindowMinutes
	}
	if r.MinEvents != nil {
		rule.MinEvents = *r.MinEvents
	}
	t, whole := rule.Threshold, rule.Threshold == math.Trunc(rule.Threshold)
	switch r.Type {
	case ErrorRate:
		if t <= 0 || t >= 1 {
			fail("threshold must be a fraction between 0 and 1, exclusive")
		}
	case LatencyP95:
		if t <= 0 || t >= latencyLimitMS {
			fail("threshold must be above 0 and below %d ms", latencyLimitMS)
		}
	case Inactivity:
		if t < 1 || t > maxSilenceMinutes || !whole {
			fail("threshold must be whole minutes, 1 to %d", maxSilenceMinutes)
		}
	default:
		fail("type must be %s, %s or %s", ErrorRate, LatencyP95, Inactivity)
	}
	switch {
	case r.Type == Inactivity && r.WindowMinutes != nil:
		fail("window_minutes does not apply to %s", Inactivity)
	case (r.Type == ErrorRate || r.Type == LatencyP95) &&
		(rule.WindowMinutes < 1 || rule.WindowMinutes > maxWindowMinutes):
		fail("window_minutes must be 1 to %d", maxWindowMinutes)
	}
	if rule.MinEvents < 1 {
		fail("min_events must be at least 1")
	}
	switch r.Severity {
	case Low, Medium, High, Critical:
	default:
		fail("severity must be %s, %s, %s or %s", Low, Medium, High, Critical)
	}
	return rule
}

// MaxWindow is the longest window of the rules: how far back minutes are needed.
func MaxWindow(rules []Rule) time.Duration {
	longest := 0
	for _, r := range rules {
		longest = max(longest, r.WindowMinutes)
	}
	return time.Duration(longest) * time.Minute
}
