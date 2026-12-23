package simulator

import (
	"slices"
	"strings"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// The scheduled traffic of the public demo. A run sends the last complete slot,
// so every event is already in the past.
const (
	// SlotLength is the time one run covers, and so how often it is scheduled.
	SlotLength = 5 * time.Minute

	demoPrefix   = "acct-demo-sim-"
	demoAccounts = 4
	// The run id never changes: a repeated slot (retry, duplicate schedule)
	// has the same event ids, which the worker counts once.
	demoRunID = "demo"

	// Enough to pass the rules' min_events of 20 within their 5 minutes.
	demoSpikePerMinute = 8
	demoSpikeFor       = 2 * SlotLength
	// Longer than the inactivity rule's 15 minutes by a wide margin.
	demoSilenceFor = 40 * time.Minute
)

// The minutes of a slot in which the baseline sends: 2 events per account.
var demoBaselineMinutes = []time.Duration{time.Minute, 4 * time.Minute}

// LastSlot is the start of the last slot that is over at now.
func LastSlot(now time.Time) time.Time { return now.UTC().Truncate(SlotLength).Add(-SlotLength) }

// DemoSlot returns the events of the slot that starts at slot, in time order.
// All accounts send a little. At 3, 9, 15 and 21 h UTC the first account spikes
// for 10 minutes; at 6 and 18 h the second is silent for 40.
func DemoSlot(slot time.Time) []telemetry.Event {
	slot = slot.UTC().Truncate(SlotLength)
	hour := slot.Hour()
	intoHour := slot.Sub(slot.Truncate(time.Hour))
	spiking := hour%6 == 3 && intoHour < demoSpikeFor
	silent := hour%12 == 6 && intoHour < demoSilenceFor

	base := Config{Scenario: Normal, RunID: demoRunID, Prefix: demoPrefix, Accounts: demoAccounts, PerMinute: 1}
	var events []telemetry.Event
	for _, offset := range demoBaselineMinutes {
		for _, e := range base.Minute(slot.Add(offset)) {
			if (spiking && e.AccountID == base.Account(1)) || (silent && e.AccountID == base.Account(2)) {
				continue
			}
			events = append(events, e)
		}
	}
	if spiking {
		spike := Config{Scenario: Spike, RunID: demoRunID, Prefix: demoPrefix, Accounts: 1, PerMinute: demoSpikePerMinute, AnomalyFrom: slot}
		for m := time.Duration(0); m < SlotLength; m += time.Minute {
			events = append(events, spike.Minute(slot.Add(m))...)
		}
	}
	slices.SortStableFunc(events, func(a, b telemetry.Event) int { return strings.Compare(a.OccurredAt, b.OccurredAt) })
	return events
}
