// Package simulator generates synthetic telemetry. It does no I/O and reads no
// clock or global randomness: the same configuration and minute always give the
// same events.
package simulator

import (
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// Scenario is a kind of traffic.
type Scenario string

// The scenarios. In Spike and Silent the first account misbehaves; Load is
// Normal traffic that the sender paces at a total rate.
const (
	Normal Scenario = "normal"
	Spike  Scenario = "spike"
	Silent Scenario = "silent"
	Load   Scenario = "load"
)

const (
	// errorEvery spaces the errors of normal traffic: any run of 20 or more
	// consecutive events of an account then has at most 10% errors.
	errorEvery = 25
	// spikeErrorEvery makes half of the calls of a spiking account fail.
	spikeErrorEvery = 2

	// timeLayout has a fixed width, so that times sort as strings.
	timeLayout = "2006-01-02T15:04:05.000Z"
)

var endpoints = []string{"/v1/payments", "/v1/orders", "/v1/accounts", "/v1/reports"}

// Config describes the traffic of a fleet of accounts.
type Config struct {
	Scenario  Scenario
	RunID     string // another run id gives other event ids
	Prefix    string // account ids are Prefix and a number
	Accounts  int
	PerMinute int // events per account and minute
	// AnomalyFrom is the first minute in which the first account spikes or is
	// silent. Unused by the other scenarios.
	AnomalyFrom time.Time
}

// Account is the id of the n-th account, from 1.
func (c Config) Account(n int) string { return fmt.Sprintf("%s%03d", c.Prefix, n) }

// Affected is the account that misbehaves, or empty.
func (c Config) Affected() string {
	if c.Scenario == Spike || c.Scenario == Silent {
		return c.Account(1)
	}
	return ""
}

// Minute returns the events of the minute that at belongs to, in time order.
func (c Config) Minute(at time.Time) []telemetry.Event {
	start := at.UTC().Truncate(time.Minute)
	minute := start.Unix() / 60
	key := sha256.Sum256([]byte(strings.Join([]string{c.RunID, c.Prefix, string(c.Scenario)}, "\x00")))
	slot := time.Minute / time.Duration(c.PerMinute)

	events := make([]telemetry.Event, 0, c.Accounts*c.PerMinute)
	for n := 1; n <= c.Accounts; n++ {
		anomalous := n == 1 && c.Affected() != "" && !start.Before(c.AnomalyFrom)
		if anomalous && c.Scenario == Silent {
			continue
		}
		rng := rand.New(rand.NewChaCha8(sha256.Sum256(fmt.Appendf(key[:], "%d/%d", n, minute)))) //nolint:gosec // synthetic data, reproducible on purpose
		for i := range c.PerMinute {
			// The position of the event in all the traffic of the account.
			seq := minute*int64(c.PerMinute) + int64(i)
			every := int64(errorEvery)
			latency := normalLatency(rng)
			if anomalous {
				every = spikeErrorEvery
				latency = 2500 + rng.IntN(3500)
			}
			e := telemetry.Event{
				EventID:    fmt.Sprintf("sim-%x-%d-%d-%d", key[:8], n, minute, i),
				AccountID:  c.Account(n),
				Type:       telemetry.TypeAPICall,
				Status:     telemetry.StatusOK,
				LatencyMS:  &latency,
				OccurredAt: start.Add(time.Duration(i)*slot + time.Duration(rng.Int64N(int64(slot)))).Format(timeLayout),
				Endpoint:   endpoints[rng.IntN(len(endpoints))],
			}
			if (seq+int64(n))%every == 0 {
				e.Status = telemetry.StatusError
			}
			if rng.IntN(10) == 0 {
				e.Type, e.Endpoint = telemetry.TypeLogin, "/v1/login"
			}
			events = append(events, e)
		}
	}
	slices.SortStableFunc(events, func(a, b telemetry.Event) int { return strings.Compare(a.OccurredAt, b.OccurredAt) })
	return events
}

// normalLatency is mostly fast with a small slow tail, always under 2000 ms, so
// that normal traffic cannot breach a p95 threshold of that or more.
func normalLatency(rng *rand.Rand) int {
	if rng.IntN(100) < 3 {
		return 500 + rng.IntN(1300)
	}
	return 30 + min(int(rng.ExpFloat64()*60), 420)
}
