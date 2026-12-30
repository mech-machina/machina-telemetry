package httptel_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/mech-machina/machina-telemetry/httptel"
)

func TestHandlerSkipsProbes(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	h := httptel.Handler(http.NotFoundHandler(), "s", otelhttp.WithTracerProvider(provider))

	for _, path := range []string{"/healthz", "/things"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	if got := len(recorder.Ended()); got != 1 {
		t.Errorf("spans = %d, want 1", got)
	}
}
