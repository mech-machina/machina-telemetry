package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"

	telemetry "github.com/mech-machina/machina-telemetry"
)

func TestSetupRejectsBadConfig(t *testing.T) {
	for name, cfg := range map[string]telemetry.Config{
		"no service":      {},
		"endpoint no url": {Service: "s", Endpoint: "otelcol:4318"},
	} {
		if _, err := telemetry.Setup(context.Background(), cfg); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestExportAndLogCorrelation(t *testing.T) {
	var mu sync.Mutex
	paths := map[string]int{}
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		defer mu.Unlock()
		paths[r.URL.Path]++
	}))
	defer collector.Close()

	var out bytes.Buffer
	tel, err := telemetry.Setup(context.Background(), telemetry.Config{Service: "s", Endpoint: collector.URL, Output: &out})
	if err != nil {
		t.Fatal(err)
	}
	ctx, span := otel.Tracer("t").Start(context.Background(), "op")
	tel.Logger.With("a", 1).WithGroup("g").InfoContext(ctx, "hello", "b", 2)
	span.End()
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	var record struct {
		TraceID string `json:"trace_id"`
		SpanID  string `json:"span_id"`
		A       int    `json:"a"`
		G       struct {
			B int `json:"b"`
		} `json:"g"`
	}
	if err := json.Unmarshal(out.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record.TraceID != span.SpanContext().TraceID().String() || record.SpanID == "" || record.A != 1 || record.G.B != 2 {
		t.Errorf("record = %s", out.String())
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range []string{"/v1/traces", "/v1/metrics"} {
		if paths[p] == 0 {
			t.Errorf("nothing sent to %s: %v", p, paths)
		}
	}
}
