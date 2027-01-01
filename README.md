# machina-telemetry

Logging, tracing and metrics setup for Go services: JSON `slog` on stdout, OpenTelemetry over OTLP/HTTP.

```go
tel, err := telemetry.Setup(ctx, telemetry.Config{Service: "conduit", Endpoint: cfg.OTLPEndpoint})
if err != nil {
	return err
}
defer tel.Shutdown(context.WithoutCancel(ctx))
```

`Setup` is for binaries. Libraries take a `*slog.Logger` and use the OpenTelemetry API; they never import it.

| Package | What it does |
|---|---|
| `telemetry` (module root) | logger with `trace_id`/`span_id`, trace and metric providers, propagator, Go runtime metrics, flush |
| `httptel` | `net/http` server and client spans and metrics; health probes are skipped |
| `connecttel` | Connect RPC spans and metrics |
| `redislive` | span starts and ends on a Redis stream, for a live view |

To publish live events, add the processor; `Setup` installs it only when `Endpoint` is set:

```go
live, err := redislive.New(cfg.RedisURL, "conduit", logger, redislive.WithAttributes("rpc.method"))
if err != nil {
	return err
}
tel, err := telemetry.Setup(ctx, telemetry.Config{
	Service: "conduit", Endpoint: cfg.OTLPEndpoint,
	SpanProcessors: []sdktrace.SpanProcessor{live},
})
```

`tel.Shutdown` stops the processor. `logger` is the service's own, built before `Setup`.

Log with the `*Context` methods inside a span. An empty `Endpoint` exports nothing.

Test with `~/bin/dev-run sh -c 'go vet ./... && go test -race ./...'`.

Licence: Apache-2.0.
