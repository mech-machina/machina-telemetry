# obs: instrument operations, dependency calls, queues and pools in one package

- **Spec format:** 1

## Purpose
Instrumenting one function by hand takes a span, a duration metric, outcome classification, logs, and gauges for any
queue, so services leave parts out: dropped work and failed writes go unseen. A new `obs` package in this module does
this with one call at the start of an operation and one at the end, and does the equivalent for calls to external
dependencies, in-process queues and connection pools.

## Scope
- An operation records a span, its duration and outcome, and how many are active.
- A dependency call adds a deadline, optional retries, an attempt count and a client span.
- A queue records depth, capacity, oldest item age, wait time and drops, and runs its consumers.
- A connection pool reports the statistics its owner supplies.
- Payloads can be logged for selected accounts or runs, in any environment including production.
- The package documentation and README say libraries may import `obs`.
- The surface already agreed is `docs/obs-surface.md`.

## Out of scope
- Streams. They are added when a caller needs them.
- Inbound RPC and HTTP instrumentation, which `connecttel` and `httptel` keep doing.
- Per-attempt OTel semantic convention metrics, which client instrumentation libraries emit.
- Moving any service to `obs`, alerts and dashboards.
- The behavior of `Setup`.

## Stack and commands
- Go 1.26.9, OpenTelemetry API 1.48, `log/slog`. No datastore.
- Build and vet: `~/bin/dev-run go build ./...`, `~/bin/dev-run go vet ./...`
- Lint: `~/bin/dev-run golangci-lint run ./...`
- Test: `~/bin/dev-run go test ./...`

## Success criteria
- R1: Ending an operation ends its span and records `operation.duration` (histogram, s) with `operation`, `outcome` and `error.type`.
- R2: `outcome` is `ok`, `error`, `timeout` or `canceled`, and a failed operation's span status is error.
- R3: `operation.active` rises when an operation starts and falls when it ends.
- R4: Attributes meant for spans and logs never appear on a metric; only attributes declared bounded do.
- R5: A detached operation starts a new trace linked to its origin and logs its own failure at Error.
- R6: A dependency call is cancelled at its deadline and records `dependency.call.duration` (histogram, s) with `dependency`, `operation`, `outcome` and `error.type`.
- R7: A dependency retries only when configured to and the error is retryable, and records `dependency.attempts` (counter).
- R8: Putting into a full or stopped queue returns at once, reports refusal, and adds to `work.dropped` with its reason.
- R9: A queue reports `queue.depth`, `queue.capacity` and `queue.oldest.age` (gauges) and `queue.wait.duration` (histogram, s).
- R10: A stopped queue counts every item it did not handle as dropped with reason `shutdown`.
- R11: A registered pool reports `pool.connections.in_use`, `.idle` and `.max` (gauges) and `pool.waits`, `pool.timeouts` and `pool.wait.duration` (counters), until it is closed.
- R12: A payload is logged only when a configured selector matches, at Debug even if the service logger is at Info.
- R13: A logged payload has known secret fields redacted, is truncated to 4 KB, and carries its full size.
- R14: A malformed payload selector setting fails construction.
- R15: Every histogram uses one of the named bucket presets, never the OTel defaults.
- R16: `obs` imports neither the OpenTelemetry SDK nor this module's root package.

## Errors and logging
- A synchronous operation that fails is not logged by `obs`; its caller handles the error.
- A detached operation or queue consumer that fails is logged at Error, with `error`.
- Each retry is logged at Warn with `error`; the last error is returned to the caller.
- Each drop is counted; its Warn line is limited to one per interval per operation and reason.
- Success is not logged unless enabled, and then at Debug.
- A service started with payload selectors logs one Warn naming them.
- Instrument creation errors are returned from the constructor.
- Errors recorded on spans and logs must not include payloads.

## Components and boundaries
- Instrumentation package: records signals for its caller's work; depends on `slog` and the OTel API only; never starts a goroutine unless the caller runs a queue.
- Setup package: still the only builder of providers and exporters; does not depend on the instrumentation package.
- Queue: owns its buffered items; its consumers run only while the caller's run call is active.

## Applies
- **New network contracts:** no
- **New persistent state:** no
- **New cross-component flow:** no
- **New or changed components:** yes

## Component changes
- Instrumentation package added: depended on by service binaries and libraries. The setup package cannot own it, because libraries must not import the SDK and exporters that package builds.

## Decisions
- Logical calls are recorded as `dependency.call.duration`: semantic convention metrics measure one attempt, and `httptel` already emits the HTTP one.
- Bucket presets in seconds: fast .0001 to 1, default .005 to 10, slow .1 to 300.
- Pools are included now and streams are not.
- Libraries may import `obs` and nothing else in this module.
- Assumption: a bucket preset applies to everything one instance records, because one OTel instrument has one set of boundaries.
- Assumption: a payload size histogram is recorded only for payloads passed to the payload call.
- Assumption: retries are only for calls the caller declares safe to repeat by configuring them.

## Files to change
- doc.go
- README.md
