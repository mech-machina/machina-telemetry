package obs

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

var errPanicked = errors.New("operation panicked")

type startConfig struct {
	attrs      []slog.Attr
	bounded    []attribute.KeyValue
	link       trace.Link
	isDetached bool
}

// StartOption describes one operation.
type StartOption func(*startConfig)

// Attrs adds attributes to the operation's span and logs, never to a metric.
func Attrs(attrs ...slog.Attr) StartOption {
	return func(c *startConfig) { c.attrs = append(c.attrs, attrs...) }
}

// Bounded adds an attribute to the operation's metrics, span and logs. Its values must be a small
// fixed set: never an ID or a path.
func Bounded(key, value string) StartOption {
	return func(c *startConfig) { c.bounded = append(c.bounded, attribute.String(key, value)) }
}

// Detached marks work that outlives its origin: it starts a new trace linked to link, and logs its
// own failure. Pass a context that the origin's end does not cancel.
func Detached(link trace.Link) StartOption {
	return func(c *startConfig) { c.link, c.isDetached = link, true }
}

// Op is one running operation.
type Op struct {
	scope   *Scope
	name    string
	span    trace.Span
	started time.Time
	config  startConfig
	isEnded atomic.Bool
}

// Start begins operation, a bounded name. The returned context carries its span; [Op.End] must be
// called.
func (s *Scope) Start(ctx context.Context, operation string, opts ...StartOption) (context.Context, *Op) {
	o := &Op{scope: s, name: operation, started: time.Now()}
	for _, opt := range opts {
		opt(&o.config)
	}
	attrs := slices.Concat(spanAttrs(o.config.attrs), o.metricAttrs())
	spanOpts := []trace.SpanStartOption{trace.WithAttributes(attrs...)}
	if o.config.isDetached {
		spanOpts = append(spanOpts, trace.WithNewRoot())
		if o.config.link.SpanContext.IsValid() {
			spanOpts = append(spanOpts, trace.WithLinks(o.config.link))
		}
	}
	ctx, o.span = s.tracer.Start(ctx, operation, spanOpts...)
	s.metrics.opActive.Add(ctx, 1, metric.WithAttributes(o.metricAttrs()...))
	return ctx, o
}

// metricAttrs are the bounded attributes and the operation, which wins over one of the same key.
func (o *Op) metricAttrs() []attribute.KeyValue {
	return append(slices.Clip(o.config.bounded), attribute.String(keyOperation, o.name))
}

func (o *Op) logAttrs() []slog.Attr {
	attrs := slices.Clone(o.config.attrs)
	for _, kv := range o.config.bounded {
		attrs = append(attrs, slog.String(string(kv.Key), kv.Value.AsString()))
	}
	return attrs
}

// End records the operation's result, read from err when called, so that it can be deferred with
// the address of a named result. A nil err means success. Later calls do nothing.
func (o *Op) End(ctx context.Context, err *error) {
	if o.isEnded.Swap(true) {
		return
	}
	var failure error
	if err != nil {
		failure = *err
	}
	// End is deferred, so it sees a panic in flight: record a failure, then let the panic continue.
	// The panic value stays out of the signals, since it may hold a payload.
	if p := recover(); p != nil {
		failure = errPanicked
		defer panic(p)
	}
	s := o.scope
	result := outcomeOf(failure)
	// The result is recorded even when the caller's context is already done.
	ctx = trace.ContextWithSpan(context.WithoutCancel(ctx), o.span)
	s.metrics.opActive.Add(ctx, -1, metric.WithAttributes(o.metricAttrs()...))
	s.metrics.opDuration.Record(ctx, time.Since(o.started).Seconds(),
		metric.WithAttributes(append(o.metricAttrs(), resultAttrs(result, errorType(result, failure))...)...))
	switch {
	case failure != nil:
		failSpan(o.span, failure)
		if o.config.isDetached {
			s.log(ctx, slog.LevelError, "operation failed", o.name, o.logAttrs(), slog.Any("error", failure))
		}
	case s.isSuccessLog:
		s.log(ctx, slog.LevelDebug, "operation done", o.name, o.logAttrs())
	}
	o.span.End()
}

// Link is a link to the operation's span, for [Detached] work it causes.
func (o *Op) Link() trace.Link { return trace.Link{SpanContext: o.span.SpanContext()} }

// Span is the operation's span.
func (o *Op) Span() trace.Span { return o.span }
