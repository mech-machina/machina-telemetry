// Package connecttel adds spans and request metrics to Connect RPC handlers and clients.
package connecttel

import (
	"fmt"

	"connectrpc.com/connect"
	"connectrpc.com/otelconnect"
)

// NewInterceptor returns a connect-go v1 interceptor for handlers and clients. Peer addresses stay
// out of server attributes, keeping them bounded. An incoming trace context is linked, not
// continued; pass otelconnect.WithTrustRemote for callers inside the trust boundary.
func NewInterceptor(opts ...otelconnect.Option) (connect.Interceptor, error) {
	i, err := otelconnect.NewInterceptor(opts...)
	if err != nil {
		return nil, fmt.Errorf("connecttel: %w", err)
	}
	return i, nil
}
