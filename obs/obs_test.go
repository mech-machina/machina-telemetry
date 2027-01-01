package obs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/mech-machina/machina-telemetry/obs"
)

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type harness struct {
	scope  *obs.Scope
	logs   *logBuffer
	reader *sdkmetric.ManualReader
	spans  *tracetest.SpanRecorder
	tracer *sdktrace.TracerProvider
}

func newHarness(t *testing.T, level slog.Level, opts ...obs.Option) *harness {
	t.Helper()
	h := &harness{logs: &logBuffer{}, reader: sdkmetric.NewManualReader(), spans: tracetest.NewSpanRecorder()}
	h.tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(h.spans))
	meters := sdkmetric.NewMeterProvider(sdkmetric.WithReader(h.reader))
	t.Cleanup(func() {
		_ = h.tracer.Shutdown(context.Background())
		_ = meters.Shutdown(context.Background())
	})
	logger := slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: level}))
	var err error
	h.scope, err = obs.New("test", logger,
		append([]obs.Option{obs.WithMeterProvider(meters), obs.WithTracerProvider(h.tracer)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// records returns the log records with the given message.
func (h *harness) records(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for line := range strings.Lines(h.logs.String()) {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r["msg"] == msg {
			found = append(found, r)
		}
	}
	return found
}

func (h *harness) metrics(t *testing.T) map[string]metricdata.Aggregation {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := h.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]metricdata.Aggregation{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			out[m.Name] = m.Data
		}
	}
	return out
}

type point struct {
	attrs  map[string]string
	value  float64 // a sum or gauge value, or a histogram's sum
	count  uint64
	bounds []float64
}

func (h *harness) points(t *testing.T, name string) []point {
	t.Helper()
	var out []point
	switch data := h.metrics(t)[name].(type) {
	case metricdata.Sum[int64]:
		for _, p := range data.DataPoints {
			out = append(out, point{attrs: attrMap(p.Attributes), value: float64(p.Value)})
		}
	case metricdata.Sum[float64]:
		for _, p := range data.DataPoints {
			out = append(out, point{attrs: attrMap(p.Attributes), value: p.Value})
		}
	case metricdata.Gauge[int64]:
		for _, p := range data.DataPoints {
			out = append(out, point{attrs: attrMap(p.Attributes), value: float64(p.Value)})
		}
	case metricdata.Gauge[float64]:
		for _, p := range data.DataPoints {
			out = append(out, point{attrs: attrMap(p.Attributes), value: p.Value})
		}
	case metricdata.Histogram[float64]:
		for _, p := range data.DataPoints {
			out = append(out, point{attrMap(p.Attributes), p.Sum, p.Count, p.Bounds})
		}
	case metricdata.Histogram[int64]:
		for _, p := range data.DataPoints {
			out = append(out, point{attrMap(p.Attributes), float64(p.Sum), p.Count, p.Bounds})
		}
	case nil:
	default:
		t.Fatalf("%s: unexpected data %T", name, data)
	}
	return out
}

// one returns the only point of a metric.
func (h *harness) one(t *testing.T, name string) point {
	t.Helper()
	points := h.points(t, name)
	if len(points) != 1 {
		t.Fatalf("%s: %d points, want 1: %+v", name, len(points), points)
	}
	return points[0]
}

func attrMap(set attribute.Set) map[string]string {
	m := map[string]string{}
	for _, kv := range set.ToSlice() {
		m[string(kv.Key)] = kv.Value.String()
	}
	return m
}

func TestNewRejectsBadConfig(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	tests := []struct {
		name   string
		scope  string
		logger *slog.Logger
		opt    obs.Option
	}{
		{"no name", "", logger, obs.WithSuccessLog(false)},
		{"no logger", "s", nil, obs.WithSuccessLog(false)},
		{"unknown buckets", "s", logger, obs.WithBuckets(99)},
		{"negative drop interval", "s", logger, obs.WithDropLogInterval(-1)},
		{"selector without value", "s", logger, obs.WithPayloads("account")},
		{"selector with empty value", "s", logger, obs.WithPayloads("account=")},
		{"selector with empty key", "s", logger, obs.WithPayloads("=1")},
		{"selector match all", "s", logger, obs.WithPayloads("account=*")},
		{"selector trailing comma", "s", logger, obs.WithPayloads("account=1,")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := obs.New(tt.scope, tt.logger, tt.opt); err == nil {
				t.Error("no error")
			}
		})
	}
}

// R16.
func TestImportsNeitherSDKNorSetup(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	for dep := range strings.Lines(string(out)) {
		dep = strings.TrimSpace(dep)
		if strings.HasPrefix(dep, "go.opentelemetry.io/otel/sdk") ||
			dep == "github.com/mech-machina/machina-telemetry" ||
			strings.HasPrefix(dep, "github.com/redis/") {
			t.Errorf("obs depends on %s", dep)
		}
	}
}
