package telemetry

import (
	"context"
	"log/slog"
	"slices"

	"go.opentelemetry.io/otel/trace"
)

// traceHandler adds trace_id and span_id at the top level of records logged inside a span, where
// the log collector reads them, including for loggers that have opened a group.
type traceHandler struct {
	slog.Handler
	// root is the handler nothing was derived from; ops replays what has been since.
	root    slog.Handler
	ops     []func(slog.Handler) slog.Handler
	grouped bool
}

func newTraceHandler(h slog.Handler) traceHandler {
	return traceHandler{Handler: h, root: h}
}

func (h traceHandler) Handle(ctx context.Context, r slog.Record) error {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return h.Handler.Handle(ctx, r)
	}
	ids := []slog.Attr{slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String())}
	if !h.grouped {
		r.AddAttrs(ids...)
		return h.Handler.Handle(ctx, r)
	}
	derived := h.root.WithAttrs(ids)
	for _, op := range h.ops {
		derived = op(derived)
	}
	return derived.Handle(ctx, r)
}

func (h traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return h.derive(func(s slog.Handler) slog.Handler { return s.WithAttrs(attrs) })
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := h.derive(func(s slog.Handler) slog.Handler { return s.WithGroup(name) })
	next.grouped = true
	return next
}

func (h traceHandler) derive(op func(slog.Handler) slog.Handler) traceHandler {
	h.Handler = op(h.Handler)
	h.ops = append(slices.Clip(h.ops), op)
	return h
}
