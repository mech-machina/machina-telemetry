package obs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const keyPool = "pool"

// PoolStats is a connection pool's state. Waits, Timeouts and WaitTime are totals since the pool
// was made.
type PoolStats struct {
	InUse, Idle, Max int
	Waits, Timeouts  int64
	WaitTime         time.Duration
}

type poolRegistration struct {
	name         string
	registration metric.Registration
	once         sync.Once
	err          error
}

// Close stops reporting the pool.
func (p *poolRegistration) Close() error {
	p.once.Do(func() {
		if err := p.registration.Unregister(); err != nil {
			p.err = fmt.Errorf("obs: pool %s: %w", p.name, err)
		}
	})
	return p.err
}

// RegisterPool reports the pool name until the returned closer is closed. stats is called at each
// metric collection, from another goroutine.
func (s *Scope) RegisterPool(name string, stats func() PoolStats) (io.Closer, error) {
	if name == "" || stats == nil {
		return nil, errors.New("obs: pool needs a name and a stats function")
	}
	m := s.metrics.pool
	attrs := metric.WithAttributes(attribute.String(keyPool, name))
	reg, err := s.meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		p := stats()
		o.ObserveInt64(m.inUse, int64(p.InUse), attrs)
		o.ObserveInt64(m.idle, int64(p.Idle), attrs)
		o.ObserveInt64(m.maxConns, int64(p.Max), attrs)
		o.ObserveInt64(m.waits, p.Waits, attrs)
		o.ObserveInt64(m.timeouts, p.Timeouts, attrs)
		o.ObserveFloat64(m.waitDuration, p.WaitTime.Seconds(), attrs)
		return nil
	}, m.inUse, m.idle, m.maxConns, m.waits, m.timeouts, m.waitDuration)
	if err != nil {
		return nil, fmt.Errorf("obs: pool %s: %w", name, err)
	}
	return &poolRegistration{name: name, registration: reg}, nil
}
