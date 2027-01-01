package obs

import (
	"errors"

	"go.opentelemetry.io/otel/metric"
)

// payloadBytes are the boundaries of the one histogram that is not a duration.
var payloadBytes = []float64{256, 1024, 4096, 16384, 65536, 262144, 1048576, 4194304}

type instruments struct {
	opDuration   metric.Float64Histogram
	opActive     metric.Int64UpDownCounter
	dropped      metric.Int64Counter
	callDuration metric.Float64Histogram
	attempts     metric.Int64Counter
	payloadSize  metric.Int64Histogram
	queue        queueInstruments
	pool         poolInstruments
}

type queueInstruments struct {
	depth, capacity metric.Int64ObservableGauge
	oldest          metric.Float64ObservableGauge
	wait            metric.Float64Histogram
}

type poolInstruments struct {
	inUse, idle, maxConns metric.Int64ObservableGauge
	waits, timeouts       metric.Int64ObservableCounter
	waitDuration          metric.Float64ObservableCounter
}

// builder creates instruments and collects what fails.
type builder struct {
	meter   metric.Meter
	buckets []float64
	errs    []error
}

func (b *builder) keep(err error) { b.errs = append(b.errs, err) }

func (b *builder) duration(name string) metric.Float64Histogram {
	h, err := b.meter.Float64Histogram(name, metric.WithUnit("s"), metric.WithExplicitBucketBoundaries(b.buckets...))
	b.keep(err)
	return h
}

func (b *builder) counter(name string) metric.Int64Counter {
	c, err := b.meter.Int64Counter(name)
	b.keep(err)
	return c
}

func (b *builder) gauge(name string) metric.Int64ObservableGauge {
	g, err := b.meter.Int64ObservableGauge(name)
	b.keep(err)
	return g
}

func (b *builder) total(name string) metric.Int64ObservableCounter {
	c, err := b.meter.Int64ObservableCounter(name)
	b.keep(err)
	return c
}

func newInstruments(meter metric.Meter, buckets []float64) (instruments, error) {
	b := &builder{meter: meter, buckets: buckets}
	i := instruments{
		opDuration:   b.duration("operation.duration"),
		dropped:      b.counter("work.dropped"),
		callDuration: b.duration("dependency.call.duration"),
		attempts:     b.counter("dependency.attempts"),
		queue:        b.queue(),
		pool:         b.pool(),
	}
	var err error
	i.opActive, err = meter.Int64UpDownCounter("operation.active")
	b.keep(err)
	i.payloadSize, err = meter.Int64Histogram("payload.size", metric.WithUnit("By"),
		metric.WithExplicitBucketBoundaries(payloadBytes...))
	b.keep(err)
	return i, errors.Join(b.errs...)
}

func (b *builder) queue() queueInstruments {
	q := queueInstruments{
		depth:    b.gauge("queue.depth"),
		capacity: b.gauge("queue.capacity"),
		wait:     b.duration("queue.wait.duration"),
	}
	var err error
	q.oldest, err = b.meter.Float64ObservableGauge("queue.oldest.age", metric.WithUnit("s"))
	b.keep(err)
	return q
}

func (b *builder) pool() poolInstruments {
	p := poolInstruments{
		inUse:    b.gauge("pool.connections.in_use"),
		idle:     b.gauge("pool.connections.idle"),
		maxConns: b.gauge("pool.connections.max"),
		waits:    b.total("pool.waits"),
		timeouts: b.total("pool.timeouts"),
	}
	var err error
	p.waitDuration, err = b.meter.Float64ObservableCounter("pool.wait.duration", metric.WithUnit("s"))
	b.keep(err)
	return p
}
