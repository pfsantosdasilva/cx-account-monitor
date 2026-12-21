# Event contracts

JSON Schemas (draft 2020-12) for the events this service produces and accepts. `samples/` holds valid examples.

| Event | Direction | Transport | `source` |
| --- | --- | --- | --- |
| `incident.detected` | produced | EventBridge bus `cx-bus` (the schema describes `detail`) | `cx.incident-service` |
| `telemetry.event` | accepted | HTTP API, one object or a batch | n/a |

A telemetry batch is `{"events": [...]}` with 1 to 100 events (`samples/telemetry.batch.json`). The schema describes
one event. The Go validation in `internal/telemetry` enforces the same rules and also rejects an `occurred_at` more
than 5 minutes in the future or older than 7 days.

Rules: every event has a required `event_id` (consumers dedupe on it), timestamps are RFC 3339 strings, free text
has `maxLength`, and `additionalProperties` is `false`.
