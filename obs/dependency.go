package obs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	keyDependency = "dependency"
	keyKind       = "dependency.kind"
)

// Kind is what sort of system a [Dependency] is; it is recorded on its spans.
type Kind int

// The dependency kinds.
const (
	KindOther Kind = iota
	KindRPC
	KindHTTP
	KindDB
	KindEmbedded
)

func (k Kind) name() (string, error) {
	switch k {
	case KindOther:
		return "other", nil
	case KindRPC:
		return "rpc", nil
	case KindHTTP:
		return "http", nil
	case KindDB:
		return "db", nil
	case KindEmbedded:
		return "embedded", nil
	}
	return "", fmt.Errorf("obs: unknown dependency kind %d", k)
}

// Dependency is an external system that is called with a deadline. It is safe for concurrent use.
type Dependency struct {
	scope     *Scope
	name      string
	kind      string
	timeout   time.Duration
	attempts  int
	retryable func(error) bool
	classify  func(error) string
}

// DependencyOption configures a [Dependency].
type DependencyOption func(*Dependency)

// WithRetry makes up to attempts attempts in all, repeating at once while retryable reports true.
// Configure it only for calls that are safe to repeat.
func WithRetry(attempts int, retryable func(error) bool) DependencyOption {
	return func(d *Dependency) { d.attempts, d.retryable = attempts, retryable }
}

// WithClassifier names the error.type of a failed call. It must return one of a small fixed set; an
// empty result keeps the default.
func WithClassifier(errorType func(error) string) DependencyOption {
	return func(d *Dependency) { d.classify = errorType }
}

// Dependency returns the instrumented dependency name. timeout bounds each call, retries included.
func (s *Scope) Dependency(name string, kind Kind, timeout time.Duration, opts ...DependencyOption) (*Dependency, error) {
	if name == "" {
		return nil, errors.New("obs: dependency name is required")
	}
	if timeout <= 0 {
		return nil, fmt.Errorf("obs: dependency %s: timeout must be positive", name)
	}
	kindName, err := kind.name()
	if err != nil {
		return nil, err
	}
	d := &Dependency{scope: s, name: name, kind: kindName, timeout: timeout, attempts: 1}
	for _, opt := range opts {
		opt(d)
	}
	if d.attempts < 1 || (d.attempts > 1 && d.retryable == nil) {
		return nil, fmt.Errorf("obs: dependency %s: retry needs at least one attempt and a retryable function", name)
	}
	return d, nil
}

// Do runs call under the dependency's deadline and returns its last error. call must stop when its
// context is done.
func (d *Dependency) Do(ctx context.Context, operation string, call func(context.Context) error) error {
	s := d.scope
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	attrs := []attribute.KeyValue{attribute.String(keyDependency, d.name), attribute.String(keyOperation, operation)}
	ctx, span := s.tracer.Start(ctx, d.name+" "+operation, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(append(slices.Clip(attrs), attribute.String(keyKind, d.kind))...))
	defer span.End()

	err := d.retry(ctx, operation, metric.WithAttributes(attrs...), call)

	result, class := d.result(ctx, err)
	record := context.WithoutCancel(ctx)
	s.metrics.callDuration.Record(record, time.Since(started).Seconds(),
		metric.WithAttributes(append(slices.Clip(attrs), resultAttrs(result, class)...)...))
	switch {
	case err != nil:
		failSpan(span, err)
	case s.isSuccessLog:
		s.log(record, slog.LevelDebug, "dependency call done", operation, nil, slog.String(keyDependency, d.name))
	}
	return err
}

func (d *Dependency) retry(ctx context.Context, operation string, attrs metric.MeasurementOption,
	call func(context.Context) error,
) error {
	for attempt := 1; ; attempt++ {
		d.scope.metrics.attempts.Add(context.WithoutCancel(ctx), 1, attrs)
		err := call(ctx)
		if err == nil || attempt >= d.attempts || ctx.Err() != nil || !d.retryable(err) {
			return err
		}
		d.scope.log(ctx, slog.LevelWarn, "dependency retry", operation, nil,
			slog.String(keyDependency, d.name), slog.Int("attempt", attempt), slog.Any("error", err))
	}
}

// result reads the outcome from the deadline too, since a client may not wrap the context's error.
func (d *Dependency) result(ctx context.Context, err error) (outcome, string) {
	result := outcomeOf(err)
	switch {
	case err == nil:
		return result, ""
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		result = outcomeTimeout
	case errors.Is(ctx.Err(), context.Canceled):
		result = outcomeCanceled
	}
	if d.classify != nil {
		if class := d.classify(err); class != "" {
			return result, class
		}
	}
	return result, errorType(result, err)
}
