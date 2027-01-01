# redislive: publish span starts and ends to a Redis stream

- **Spec format:** 1

## Purpose
A span reaches the trace store only after it ends and its batch is sent, so a hung or crashed operation is invisible
while it matters. A new `redislive` package in this module publishes an event when a span starts and when it ends, so
a live view shows what a service is doing now, in less detail than a trace.

## Scope
- A span processor, installed through the setup configuration's span processors, publishes start and end events.
- Each publishing process sends a heartbeat, so a reader can tell a quiet process from a dead one.
- The README says how a service installs it.

## Out of scope
- Queue, drop and retry events, which need the `obs` package. The event type field leaves room for them.
- Installing it in any service, and deploying Redis.
- The trace export path and the behavior of `Setup`.
- Logs and metrics.

## Stack and commands
- Go 1.26.9, OpenTelemetry SDK 1.48, Redis streams, `github.com/redis/go-redis/v9`.
- Build and vet: `~/bin/dev-run go build ./...`, `~/bin/dev-run go vet ./...`
- Lint: `~/bin/dev-run golangci-lint run ./...`
- Test: `~/bin/dev-run go test ./...` with an in-process Redis fake.

## Success criteria
- R1: A span's start event is in the stream within 1 s of the span starting, while the span is still open.
- R2: A span's end event carries its duration and status.
- R3: Starting or ending a span never waits on Redis, including when Redis is unreachable.
- R4: Events that cannot be buffered or sent are counted, and the count appears in the next heartbeat.
- R5: A heartbeat is published every 5 s.
- R6: An event carries no span attribute whose key is not configured as allowed, and never a status description or span event.
- R7: The stream is trimmed to its configured length, 100000 by default.
- R8: Shutdown sends what is buffered within its context's deadline.

## Errors and logging
- A Redis failure never fails or delays the traced operation.
- A failed or dropped event is not retried.
- Publish failures are logged at Warn with the error, at most once per minute.
- A malformed configuration is returned by the constructor.

## Components and boundaries
- Live publisher: turns span starts and ends into stream events; depends on the OTel SDK and a Redis client; holds a bounded buffer and never blocks its caller.
- Setup package: unchanged; does not depend on the publisher.

## Applies
- **New network contracts:** yes
- **New persistent state:** yes
- **New cross-component flow:** yes
- **New or changed components:** yes

## Wire contract
Compatibility: new
Rules applied: STR-1, STR-2, STR-3, LIM-1, VER-5
Callers: none yet; the first reader is the trace viewer's live view.

Redis stream, key `obs:live` by default, one entry per event, all values strings.

| Field | In | Value |
|---|---|---|
| `v` | all | `1` |
| `type` | all | `span.started`, `span.ended`, `heartbeat` |
| `service` | all | service name |
| `instance` | all | random id of the publishing process |
| `time_ns` | all | Unix nanoseconds |
| `trace_id`, `span_id` | span events | hex |
| `parent_span_id` | span events | hex, empty for a root |
| `name` | span events | span name |
| `kind` | span events | `internal`, `server`, `client`, `producer`, `consumer` |
| `attrs` | span events | JSON object of allowed attributes, absent when none |
| `duration_us` | `span.ended` | integer |
| `status` | `span.ended` | `unset`, `ok`, `error` |
| `dropped` | `heartbeat` | events lost since the process started |

- Delivery is at-most-once; events from one instance are in order.
- A reader resumes from a stream entry id; trimmed entries are gone.
- Readers ignore unknown fields and unknown types.
- An entry's `attrs` is at most 4 KB; larger is omitted.

## Data model
| entity | field | type | storage | invariant |
|---|---|---|---|---|
| live event | the fields above | strings | Redis stream | immutable, trimmed by length |

No migration. Rollback is to remove the processor from a service and delete the key.

## Restart and recovery
- A restarted publisher takes a new instance id; the old instance stops sending heartbeats.
- Buffered events are lost on a crash.
- A reader starting cold reads the retained entries; an end without a start is possible and valid.

## Key flows
### A traced operation
1. Service -> publisher: a span starts.
2. Publisher -> Redis: start event.
3. Service -> publisher: the span ends.
4. Publisher -> Redis: end event.
5. Viewer -> Redis: reads both.

## Component changes
- Live publisher added: depended on by service binaries that want a live view. The setup package cannot own it, because every service would then depend on a Redis client.

## Decisions
- A span processor rather than `obs` events: it covers inbound, outbound and hand-written spans today, and `obs` does not exist yet.
- A Redis stream rather than pub/sub: a reader that connects late can rebuild what is in flight.
- Assumption: only sampled spans appear, which is every span with the default sampler.
- Assumption: publishing needs an OTLP endpoint configured, because the setup call installs processors only then.

## Files to change
- go.mod
- README.md
