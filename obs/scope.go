package obs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const defaultDropLogInterval = time.Minute

// Buckets selects the histogram boundaries, in seconds, of every duration a [Scope] records.
type Buckets int

// The bucket presets.
const (
	BucketsDefault Buckets = iota // 5ms to 10s
	BucketsFast                   // 100µs to 1s
	BucketsSlow                   // 100ms to 300s
)

func (b Buckets) seconds() ([]float64, error) {
	switch b {
	case BucketsDefault:
		return []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}, nil
	case BucketsFast:
		return []float64{.0001, .00025, .0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1}, nil
	case BucketsSlow:
		return []float64{.1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120, 300}, nil
	}
	return nil, fmt.Errorf("obs: unknown bucket preset %d", b)
}

type config struct {
	buckets      Buckets
	selectors    string
	isSuccessLog bool
	dropInterval time.Duration
	meters       metric.MeterProvider
	tracers      trace.TracerProvider
}

// Option configures a [Scope].
type Option func(*config)

// WithBuckets sets the histogram preset. Two scopes with the same name share instruments, so give
// them the same preset.
func WithBuckets(b Buckets) Option { return func(c *config) { c.buckets = b } }

// WithPayloads selects whose payloads are logged, as comma-separated key=value selectors, usually
// the LOG_PAYLOADS setting. Empty logs none.
func WithPayloads(selectors string) Option { return func(c *config) { c.selectors = selectors } }

// WithSuccessLog logs successful operations and dependency calls at Debug.
func WithSuccessLog(enabled bool) Option { return func(c *config) { c.isSuccessLog = enabled } }

// WithDropLogInterval limits drop warnings to one per interval for each operation and reason. The
// default is one minute; zero logs every drop.
func WithDropLogInterval(d time.Duration) Option { return func(c *config) { c.dropInterval = d } }

// WithMeterProvider replaces the global meter provider.
func WithMeterProvider(p metric.MeterProvider) Option { return func(c *config) { c.meters = p } }

// WithTracerProvider replaces the global tracer provider.
func WithTracerProvider(p trace.TracerProvider) Option { return func(c *config) { c.tracers = p } }

// Scope records the signals of one component. It is safe for concurrent use.
type Scope struct {
	logger       *slog.Logger
	tracer       trace.Tracer
	meter        metric.Meter
	metrics      instruments
	selectors    selectorSet
	drops        *dropLimiter
	isSuccessLog bool
}

// New returns a Scope whose tracer and meter are named name.
func New(name string, logger *slog.Logger, opts ...Option) (*Scope, error) {
	if name == "" {
		return nil, errors.New("obs: name is required")
	}
	if logger == nil {
		return nil, errors.New("obs: logger is required")
	}
	c := config{dropInterval: defaultDropLogInterval, meters: otel.GetMeterProvider(), tracers: otel.GetTracerProvider()}
	for _, opt := range opts {
		opt(&c)
	}
	if c.dropInterval < 0 {
		return nil, errors.New("obs: drop log interval is negative")
	}
	buckets, err := c.buckets.seconds()
	if err != nil {
		return nil, err
	}
	selectors, err := parseSelectors(c.selectors)
	if err != nil {
		return nil, err
	}
	s := &Scope{
		logger:       logger,
		tracer:       c.tracers.Tracer(name),
		meter:        c.meters.Meter(name),
		selectors:    selectors,
		drops:        newDropLimiter(c.dropInterval),
		isSuccessLog: c.isSuccessLog,
	}
	if s.metrics, err = newInstruments(s.meter, buckets); err != nil {
		return nil, fmt.Errorf("obs: creating instruments: %w", err)
	}
	if len(selectors) > 0 {
		logger.Warn("payload logging enabled", "selectors", selectors.String())
	}
	return s, nil
}

// log writes one record about operation, with attrs after extra.
func (s *Scope) log(ctx context.Context, level slog.Level, msg, operation string, attrs []slog.Attr, extra ...slog.Attr) {
	all := append([]slog.Attr{slog.String(keyOperation, operation)}, extra...)
	s.logger.LogAttrs(ctx, level, msg, slices.Concat(all, attrs)...)
}
