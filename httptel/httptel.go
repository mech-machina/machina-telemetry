// Package httptel adds spans and request metrics to net/http servers and clients.
package httptel

import (
	"net/http"
	"slices"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// probePaths get no spans and no request metrics.
var probePaths = []string{"/health", "/healthz", "/livez", "/readyz"}

// Handler records a span and request metrics for every request next serves, except health probes.
// operation names the server.
func Handler(next http.Handler, operation string, opts ...otelhttp.Option) http.Handler {
	probes := otelhttp.WithFilter(func(r *http.Request) bool {
		return !slices.Contains(probePaths, r.URL.Path)
	})
	return otelhttp.NewHandler(next, operation, append([]otelhttp.Option{probes}, opts...)...)
}

// Transport records a span and metrics for every outbound request and propagates the trace
// context. A nil base means http.DefaultTransport.
func Transport(base http.RoundTripper, opts ...otelhttp.Option) http.RoundTripper {
	return otelhttp.NewTransport(base, opts...)
}
