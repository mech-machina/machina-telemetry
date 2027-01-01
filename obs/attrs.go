package obs

import (
	"fmt"
	"log/slog"
	"math"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// spanAttrs converts log attributes to span attributes; a group's keys are joined with dots.
func spanAttrs(attrs []slog.Attr) []attribute.KeyValue {
	var kvs []attribute.KeyValue
	for _, a := range attrs {
		kvs = appendAttr(kvs, "", a)
	}
	return kvs
}

func appendAttr(kvs []attribute.KeyValue, prefix string, a slog.Attr) []attribute.KeyValue {
	v := a.Value.Resolve()
	key := prefix + a.Key
	switch v.Kind() {
	case slog.KindGroup:
		if a.Key != "" {
			prefix = key + "."
		}
		for _, member := range v.Group() {
			kvs = appendAttr(kvs, prefix, member)
		}
		return kvs
	case slog.KindBool:
		return append(kvs, attribute.Bool(key, v.Bool()))
	case slog.KindInt64:
		return append(kvs, attribute.Int64(key, v.Int64()))
	case slog.KindFloat64:
		return append(kvs, attribute.Float64(key, v.Float64()))
	case slog.KindUint64:
		if u := v.Uint64(); u <= math.MaxInt64 {
			return append(kvs, attribute.Int64(key, int64(u)))
		}
	case slog.KindTime:
		return append(kvs, attribute.String(key, v.Time().Format(time.RFC3339Nano)))
	case slog.KindAny:
		return append(kvs, attribute.String(key, fmt.Sprint(v.Any())))
	}
	return append(kvs, attribute.String(key, v.String()))
}

func failSpan(span trace.Span, err error) {
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}
