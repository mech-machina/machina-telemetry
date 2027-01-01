package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.32.0"
)

const defaultShutdownTimeout = 5 * time.Second

// Config describes a service's telemetry.
type Config struct {
	// Service is the service.name of every exported signal. Required. OTEL_SERVICE_NAME, when the
	// operator sets it, overrides it.
	Service string
	// Endpoint is the OTLP/HTTP base URL, for example "http://otelcol.observability.svc:4318".
	// Empty exports nothing over OTLP.
	Endpoint string
	// Headers are sent on every export request.
	Headers map[string]string
	// Level is the minimum log level. Nil means Info.
	Level slog.Leveler
	// Output receives the log records. Nil means os.Stdout.
	Output io.Writer
	// ShutdownTimeout bounds the flush in Shutdown. Zero means 5s.
	ShutdownTimeout time.Duration
	// SpanProcessors run before the export processor, in order.
	SpanProcessors []sdktrace.SpanProcessor
	// WrapSpanExporter, when set, wraps the trace exporter, for example to redact span content
	// before it leaves the process.
	WrapSpanExporter func(sdktrace.SpanExporter) sdktrace.SpanExporter
	// Registerer, when set, also exposes every metric through it, for the service to serve on
	// /metrics. It works with or without Endpoint.
	Registerer prometheus.Registerer
}

// Telemetry is what Setup built. Inject Logger into the service; call Shutdown before exit.
type Telemetry struct {
	// Logger writes JSON records, adding trace_id and span_id to those logged inside a span.
	Logger *slog.Logger

	timeout   time.Duration
	shutdowns []func(context.Context) error
}

// Setup builds the logger, the trace provider when cfg.Endpoint is set, and the metric provider,
// with Go runtime metrics, when cfg.Endpoint or cfg.Registerer is set. It installs the providers, the W3C propagator and an error handler that logs to
// Logger as the OpenTelemetry globals, so call it before anything starts a span. It does not change
// slog's default logger.
func Setup(ctx context.Context, cfg Config) (*Telemetry, error) {
	if cfg.Service == "" {
		return nil, errors.New("telemetry: service is required")
	}
	var endpoint *url.URL
	if cfg.Endpoint != "" {
		u, err := url.Parse(cfg.Endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("telemetry: endpoint %q is not an http or https URL", cfg.Endpoint)
		}
		endpoint = u
	}
	if cfg.Output == nil {
		cfg.Output = os.Stdout
	}
	if cfg.ShutdownTimeout == 0 {
		cfg.ShutdownTimeout = defaultShutdownTimeout
	}

	logger := slog.New(newTraceHandler(slog.NewJSONHandler(cfg.Output, &slog.HandlerOptions{Level: cfg.Level})))
	t := &Telemetry{Logger: logger, timeout: cfg.ShutdownTimeout}
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		logger.Warn("telemetry export", "error", err)
	}))
	if endpoint == nil && cfg.Registerer == nil {
		return t, nil
	}
	if err := t.export(ctx, cfg, endpoint); err != nil {
		return nil, errors.Join(err, t.Shutdown(ctx))
	}
	return t, nil
}

func (t *Telemetry) export(ctx context.Context, cfg Config, endpoint *url.URL) error {
	// The environment comes second so that the operator's values win.
	res, err := resource.New(ctx,
		resource.WithTelemetrySDK(),
		resource.WithAttributes(semconv.ServiceName(cfg.Service)),
		resource.WithFromEnv(),
	)
	if err != nil {
		return fmt.Errorf("telemetry: building resource: %w", err)
	}

	var readers []sdkmetric.Option
	if endpoint != nil {
		if err := t.exportTraces(ctx, cfg, endpoint, res); err != nil {
			return err
		}
		metrics, err := otlpmetrichttp.New(ctx,
			otlpmetrichttp.WithEndpointURL(endpoint.JoinPath("v1/metrics").String()),
			otlpmetrichttp.WithHeaders(cfg.Headers),
		)
		if err != nil {
			return fmt.Errorf("telemetry: metric exporter: %w", err)
		}
		reader := sdkmetric.NewPeriodicReader(metrics, sdkmetric.WithProducer(runtime.NewProducer()))
		readers = append(readers, sdkmetric.WithReader(reader))
	}
	if cfg.Registerer != nil {
		reader, err := otelprom.New(otelprom.WithRegisterer(cfg.Registerer), otelprom.WithProducer(runtime.NewProducer()))
		if err != nil {
			return fmt.Errorf("telemetry: prometheus exporter: %w", err)
		}
		readers = append(readers, sdkmetric.WithReader(reader))
	}
	meters := sdkmetric.NewMeterProvider(append(readers, sdkmetric.WithResource(res))...)
	t.shutdowns = append(t.shutdowns, meters.Shutdown)
	otel.SetMeterProvider(meters)
	if err := runtime.Start(runtime.WithMeterProvider(meters)); err != nil {
		return fmt.Errorf("telemetry: runtime metrics: %w", err)
	}
	return nil
}

func (t *Telemetry) exportTraces(ctx context.Context, cfg Config, endpoint *url.URL, res *resource.Resource) error {
	spans, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(endpoint.JoinPath("v1/traces").String()),
		otlptracehttp.WithHeaders(cfg.Headers),
	)
	if err != nil {
		return fmt.Errorf("telemetry: trace exporter: %w", err)
	}
	var exporter sdktrace.SpanExporter = spans
	if cfg.WrapSpanExporter != nil {
		exporter = cfg.WrapSpanExporter(spans)
	}
	opts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res)}
	for _, p := range cfg.SpanProcessors {
		opts = append(opts, sdktrace.WithSpanProcessor(p))
	}
	tracers := sdktrace.NewTracerProvider(append(opts, sdktrace.WithBatcher(exporter))...)
	t.shutdowns = append(t.shutdowns, tracers.Shutdown)
	otel.SetTracerProvider(tracers)
	return nil
}

// Shutdown flushes and stops the providers, within the configured timeout.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	var errs []error
	for _, shutdown := range t.shutdowns {
		errs = append(errs, shutdown(ctx))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("telemetry: shutdown: %w", err)
	}
	return nil
}
