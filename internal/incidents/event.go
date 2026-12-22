package incidents

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/bus"
)

const (
	detected    = "incident.detected"
	serviceName = "cx-account-monitor"
	// maxSummary is the longest summary the contract accepts, in characters.
	maxSummary = 1000
)

// Detected is the announcement that i was opened, as described by
// contracts/events/incident.detected.json. Its id depends only on the incident,
// so every attempt to send it can be deduplicated.
func Detected(i Incident) (bus.Event, error) {
	id := i.ID + ":" + detected
	summary := i.Summary
	if r := []rune(summary); len(r) > maxSummary {
		summary = string(r[:maxSummary])
	}
	detail, err := json.Marshal(struct {
		EventID    string   `json:"event_id"`
		IncidentID string   `json:"incident_id"`
		Service    string   `json:"service"`
		Severity   string   `json:"severity"`
		Summary    string   `json:"summary"`
		DetectedAt string   `json:"detected_at"`
		AccountIDs []string `json:"account_ids"`
	}{id, i.ID, serviceName, string(i.Severity), summary, i.OpenedAt.UTC().Format(time.RFC3339), []string{i.AccountID}})
	if err != nil {
		return bus.Event{}, fmt.Errorf("encoding %s: %w", detected, err)
	}
	return bus.Event{ID: id, DetailType: detected, Detail: detail, At: i.OpenedAt}, nil
}
