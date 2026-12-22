package incidents

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/rules"
)

type property struct {
	MinLength int       `json:"minLength"`
	MaxLength int       `json:"maxLength"`
	MaxItems  int       `json:"maxItems"`
	Enum      []string  `json:"enum"`
	Items     *property `json:"items"`
}

func checkString(t *testing.T, name, v string, p property) {
	t.Helper()
	n := utf8.RuneCountInString(v)
	if n < p.MinLength || (p.MaxLength > 0 && n > p.MaxLength) || (p.Enum != nil && !slices.Contains(p.Enum, v)) {
		t.Errorf("%s = %q breaks the schema", name, v)
	}
}

func TestDetectedMatchesContract(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/events/incident.detected.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Required   []string            `json:"required"`
		Properties map[string]property `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 2, 10, 0, 0, 0, time.FixedZone("x", 3600))
	for name, summary := range map[string]string{
		"short":    "test summary",
		"longest":  strings.Repeat("x", 1000),
		"too long": strings.Repeat("é", 1001),
	} {
		t.Run(name, func(t *testing.T) {
			account := strings.Repeat("a", 100)
			i := Incident{
				ID: newID(account, "error-rate", at), AccountID: account, RuleID: "error-rate",
				Severity: rules.Critical, Summary: summary, OpenedAt: at,
			}
			event, err := Detected(i)
			if err != nil {
				t.Fatal(err)
			}
			var detail map[string]any
			if err := json.Unmarshal(event.Detail, &detail); err != nil {
				t.Fatal(err)
			}
			for _, field := range schema.Required {
				if _, ok := detail[field]; !ok {
					t.Errorf("missing required field %q", field)
				}
			}
			for field, value := range detail {
				p, ok := schema.Properties[field]
				if !ok {
					t.Errorf("unknown field %q", field)
					continue
				}
				switch v := value.(type) {
				case string:
					checkString(t, field, v, p)
				case []any:
					if len(v) > p.MaxItems {
						t.Errorf("%s has %d items", field, len(v))
					}
					for _, item := range v {
						s, _ := item.(string)
						checkString(t, field, s, *p.Items)
					}
				default:
					t.Errorf("%s has type %T", field, value)
				}
			}
			if detail["event_id"] != i.ID+":incident.detected" || event.ID != detail["event_id"] ||
				detail["incident_id"] != i.ID || detail["service"] != "cx-account-monitor" ||
				detail["detected_at"] != "2026-01-02T09:00:00Z" || event.DetailType != "incident.detected" {
				t.Errorf("event %+v, detail %v", event, detail)
			}
		})
	}
}
