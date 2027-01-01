package obs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const keyQueue = "queue"

// Queue is a bounded in-process queue that never blocks a producer. It is safe for concurrent use.
type Queue[T any] struct {
	scope        *Scope
	name         string
	buf          *buffer[T]
	registration metric.Registration
	isRunning    atomic.Bool
	closeOnce    sync.Once
	closeErr     error
}

// NewQueue returns a queue holding up to capacity items. name is a bounded name, used as the
// operation of its consumers and drops. Call [Queue.Close] to release it.
func NewQueue[T any](s *Scope, name string, capacity int) (*Queue[T], error) {
	if s == nil || name == "" {
		return nil, errors.New("obs: queue needs a scope and a name")
	}
	if capacity < 1 {
		return nil, fmt.Errorf("obs: queue %s: capacity must be positive", name)
	}
	q := &Queue[T]{scope: s, name: name, buf: newBuffer[T](capacity)}
	m := s.metrics.queue
	attrs := metric.WithAttributes(attribute.String(keyQueue, name))
	var err error
	q.registration, err = s.meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		depth, age := q.buf.snapshot()
		o.ObserveInt64(m.depth, int64(depth), attrs)
		o.ObserveInt64(m.capacity, int64(capacity), attrs)
		o.ObserveFloat64(m.oldest, age.Seconds(), attrs)
		return nil
	}, m.depth, m.capacity, m.oldest)
	if err != nil {
		return nil, fmt.Errorf("obs: queue %s: %w", name, err)
	}
	return q, nil
}

// Put adds v without waiting, and reports false when the queue is full or stopped. attrs describe
// the item in its consumer's span and logs; ctx's span is linked from the consumer's.
func (q *Queue[T]) Put(ctx context.Context, v T, attrs ...slog.Attr) bool {
	reason, isAdded := q.buf.push(entry[T]{
		value:  v,
		link:   trace.Link{SpanContext: trace.SpanContextFromContext(ctx)},
		attrs:  slices.Clone(attrs),
		queued: time.Now(),
	})
	if !isAdded {
		q.scope.Drop(ctx, q.name, reason, attrs...)
	}
	return isAdded
}

// Run handles items on workers goroutines until ctx is done or the queue is closed. It then drops
// what is waiting, and returns once the running handlers have; the queue stays stopped. handle gets
// ctx, carrying a span of its own, and its error is logged. Only one Run may be active.
func (q *Queue[T]) Run(ctx context.Context, workers int, handle func(context.Context, T) error) error {
	if workers < 1 || handle == nil {
		return fmt.Errorf("obs: queue %s: run needs workers and a handler", q.name)
	}
	if !q.isRunning.CompareAndSwap(false, true) {
		return fmt.Errorf("obs: queue %s: already running", q.name)
	}
	defer q.isRunning.Store(false)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() { q.consume(ctx, handle) })
	}
	select {
	case <-ctx.Done():
	case <-q.buf.stopped:
	}
	q.stop(context.WithoutCancel(ctx))
	wg.Wait()
	return nil
}

// Close stops the queue, drops what is waiting and stops reporting it. It does not wait for running
// handlers: wait for Run to return.
func (q *Queue[T]) Close() error {
	q.closeOnce.Do(func() {
		q.stop(context.Background())
		if err := q.registration.Unregister(); err != nil {
			q.closeErr = fmt.Errorf("obs: queue %s: %w", q.name, err)
		}
	})
	return q.closeErr
}

func (q *Queue[T]) stop(ctx context.Context) {
	for _, e := range q.buf.stop() {
		q.scope.Drop(ctx, q.name, ReasonShutdown, e.attrs...)
	}
}

func (q *Queue[T]) consume(ctx context.Context, handle func(context.Context, T) error) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.buf.stopped:
			return
		case <-q.buf.ready:
		}
		// An item not taken here is left for stop to count.
		if ctx.Err() != nil {
			return
		}
		if e, isTaken := q.buf.pop(); isTaken {
			q.process(ctx, e, handle)
		}
	}
}

func (q *Queue[T]) process(ctx context.Context, e entry[T], handle func(context.Context, T) error) {
	q.scope.metrics.queue.wait.Record(ctx, time.Since(e.queued).Seconds(),
		metric.WithAttributes(attribute.String(keyQueue, q.name)))
	ctx, op := q.scope.Start(ctx, q.name, Detached(e.link), Attrs(e.attrs...))
	var err error
	defer op.End(ctx, &err)
	err = handle(ctx, e.value)
}

type entry[T any] struct {
	value  T
	link   trace.Link
	attrs  []slog.Attr
	queued time.Time
}

// buffer holds a queue's waiting items. Each push offers one token on ready, and nothing is added
// after stop.
type buffer[T any] struct {
	capacity int
	ready    chan struct{}
	stopped  chan struct{}

	mu        sync.Mutex
	items     []entry[T]
	isStopped bool
}

func newBuffer[T any](capacity int) *buffer[T] {
	return &buffer[T]{capacity: capacity, ready: make(chan struct{}, capacity), stopped: make(chan struct{})}
}

func (b *buffer[T]) push(e entry[T]) (Reason, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.isStopped:
		return ReasonShutdown, false
	case len(b.items) >= b.capacity:
		return ReasonQueueFull, false
	}
	b.items = append(b.items, e)
	// Never blocks: until stop, there are at most as many tokens as items.
	b.ready <- struct{}{}
	return "", true
}

func (b *buffer[T]) pop() (entry[T], bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var none entry[T]
	if len(b.items) == 0 {
		return none, false
	}
	e := b.items[0]
	b.items[0] = none
	b.items = b.items[1:]
	return e, true
}

// stop refuses further items and returns those waiting.
func (b *buffer[T]) stop() []entry[T] {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.isStopped {
		b.isStopped = true
		close(b.stopped)
	}
	items := b.items
	b.items = nil
	return items
}

func (b *buffer[T]) snapshot() (depth int, oldest time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.items) == 0 {
		return 0, 0
	}
	return len(b.items), time.Since(b.items[0].queued)
}
