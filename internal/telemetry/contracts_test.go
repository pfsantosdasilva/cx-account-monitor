package telemetry

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const contractsDir = "../../contracts/events"

type schemaDoc struct {
	Schema               string                     `json:"$schema"`
	AdditionalProperties *bool                      `json:"additionalProperties"`
	Required             []string                   `json:"required"`
	Properties           map[string]json.RawMessage `json:"properties"`
}

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := fs.ReadFile(os.DirFS(contractsDir), name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func readJSON(t *testing.T, name string, v any) {
	t.Helper()
	if err := json.Unmarshal(readFile(t, name), v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func TestContractSchemas(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(contractsDir, "*.json"))
	if err != nil || len(files) < 2 {
		t.Fatalf("schemas found: %v, %v", files, err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		var s schemaDoc
		readJSON(t, name, &s)
		if s.Schema != "https://json-schema.org/draft/2020-12/schema" {
			t.Errorf("%s: $schema = %q", name, s.Schema)
		}
		if s.AdditionalProperties == nil || *s.AdditionalProperties {
			t.Errorf("%s: additionalProperties must be false", name)
		}
	}
}

func TestContractTelemetrySamples(t *testing.T) {
	for name, want := range map[string]int{"telemetry.event.json": 1, "telemetry.batch.json": 3} {
		t.Run(name, func(t *testing.T) {
			events, err := Decode(bytes.NewReader(readFile(t, "samples/"+name)))
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != want {
				t.Fatalf("events = %d, want %d", len(events), want)
			}
			if err := (Batch{Events: events}).Validate(testNow); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Keeps the Go model and the schema in sync.
func TestContractEventFieldsMatchSchema(t *testing.T) {
	var s schemaDoc
	readJSON(t, "telemetry.event.json", &s)
	var fromSchema, fromGo []string
	for name := range s.Properties {
		fromSchema = append(fromSchema, name)
	}
	for _, f := range reflect.VisibleFields(reflect.TypeFor[Event]()) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		fromGo = append(fromGo, name)
	}
	slices.Sort(fromSchema)
	slices.Sort(fromGo)
	if !slices.Equal(fromGo, fromSchema) {
		t.Errorf("Go fields %v, schema properties %v", fromGo, fromSchema)
	}

	// The decoder has its own list of keys: it must accept every property.
	all := `{"event_id":"e","account_id":"a","type":"login","status":"ok","latency_ms":1,"occurred_at":"t","endpoint":"/"}`
	var keys map[string]any
	if err := json.Unmarshal([]byte(all), &keys); err != nil || len(keys) != len(fromSchema) {
		t.Fatalf("test event has %d keys, schema has %d (%v)", len(keys), len(fromSchema), err)
	}
	if _, err := Decode(strings.NewReader(all)); err != nil {
		t.Errorf("decoding every property: %v", err)
	}
}

func TestContractIncidentSample(t *testing.T) {
	var s schemaDoc
	readJSON(t, "incident.detected.json", &s)
	var sample map[string]any
	readJSON(t, "samples/incident.detected.json", &sample)
	if len(s.Required) == 0 {
		t.Fatal("schema has no required fields")
	}
	for _, name := range s.Required {
		if _, ok := sample[name]; !ok {
			t.Errorf("sample misses required field %q", name)
		}
	}
	for name := range sample {
		if _, ok := s.Properties[name]; !ok {
			t.Errorf("sample has unknown field %q", name)
		}
	}
}
