// Package redislive publishes span starts and ends to a Redis stream, so a reader can see what a
// process is doing before its spans are exported.
//
// Delivery is at-most-once: an event that cannot be buffered or sent is counted, not retried.
package redislive

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const (
	defaultStream = "obs:live"
	defaultMaxLen = 100_000

	bufferSize        = 4096
	batchSize         = 128
	maxAttrBytes      = 4096
	heartbeatInterval = 5 * time.Second
	sendTimeout       = 2 * time.Second
	warnInterval      = time.Minute
)

type event map[string]any

// Processor is an [sdktrace.SpanProcessor] that publishes sampled spans. Install it through
// telemetry.Config.SpanProcessors. No method waits on Redis except ForceFlush and Shutdown.
type Processor struct {
	client    *redis.Client
	logger    *slog.Logger
	service   string
	instance  string
	stream    string
	maxLen    int64
	allowed   []attribute.Key
	heartbeat time.Duration

	events  chan event
	flushes chan chan struct{}
	stop    chan struct{}
	done    chan struct{}
	cancel  context.CancelFunc
	once    sync.Once
	stopped atomic.Bool
	dropped atomic.Int64
	warned  time.Time // owned by run
}

var _ sdktrace.SpanProcessor = (*Processor)(nil)

// Option configures a Processor.
type Option func(*Processor)

// WithStream sets the stream key. The default is "obs:live".
func WithStream(key string) Option { return func(p *Processor) { p.stream = key } }

// WithMaxLen sets the approximate length the stream is trimmed to. The default is 100000.
func WithMaxLen(n int64) Option { return func(p *Processor) { p.maxLen = n } }

// WithAttributes allows these span attribute keys into events. None are allowed by default.
func WithAttributes(keys ...attribute.Key) Option {
	return func(p *Processor) { p.allowed = append(p.allowed, keys...) }
}

// New returns a running Processor that publishes to the Redis at redisURL for service. It does not
// connect until it sends. Shutdown stops it.
func New(redisURL, service string, logger *slog.Logger, opts ...Option) (*Processor, error) {
	p := &Processor{
		logger:    logger,
		service:   service,
		instance:  rand.Text(),
		stream:    defaultStream,
		maxLen:    defaultMaxLen,
		heartbeat: heartbeatInterval,
		events:    make(chan event, bufferSize),
		flushes:   make(chan chan struct{}),
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
	}
	for _, opt := range opts {
		opt(p)
	}
	switch {
	case service == "":
		return nil, errors.New("redislive: service is required")
	case logger == nil:
		return nil, errors.New("redislive: logger is required")
	case p.stream == "":
		return nil, errors.New("redislive: stream is required")
	case p.maxLen <= 0:
		return nil, errors.New("redislive: max length must be positive")
	}
	options, err := redis.ParseURL(redisURL)
	if err != nil {
		// The URL may hold a password, and the parse error may quote it.
		return nil, errors.New("redislive: invalid redis url")
	}
	options.MaxRetries = -1
	options.ContextTimeoutEnabled = true
	p.client = redis.NewClient(options)

	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	go p.run(ctx)
	return p, nil
}

// OnStart publishes a span.started event.
func (p *Processor) OnStart(_ context.Context, s sdktrace.ReadWriteSpan) {
	if s.SpanContext().IsSampled() {
		p.enqueue(p.spanEvent("span.started", s, s.StartTime()))
	}
}

// OnEnd publishes a span.ended event.
func (p *Processor) OnEnd(s sdktrace.ReadOnlySpan) {
	if !s.SpanContext().IsSampled() {
		return
	}
	e := p.spanEvent("span.ended", s, s.EndTime())
	e["duration_us"] = s.EndTime().Sub(s.StartTime()).Microseconds()
	e["status"] = strings.ToLower(s.Status().Code.String())
	p.enqueue(e)
}

// ForceFlush sends what is buffered.
func (p *Processor) ForceFlush(ctx context.Context) error {
	ack := make(chan struct{})
	select {
	case p.flushes <- ack:
	case <-p.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("redislive: flush: %w", ctx.Err())
	}
	select {
	case <-ack:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("redislive: flush: %w", ctx.Err())
	}
}

// Shutdown sends what is buffered, within ctx's deadline, and closes the Redis client.
func (p *Processor) Shutdown(ctx context.Context) error {
	p.once.Do(func() {
		p.stopped.Store(true)
		close(p.stop)
	})
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		p.cancel()
		<-p.done
		return fmt.Errorf("redislive: shutdown: %w", ctx.Err())
	}
}

func (p *Processor) base(kind string, at time.Time) event {
	return event{"v": "1", "type": kind, "service": p.service, "instance": p.instance, "time_ns": at.UnixNano()}
}

func (p *Processor) spanEvent(kind string, s sdktrace.ReadOnlySpan, at time.Time) event {
	e := p.base(kind, at)
	sc := s.SpanContext()
	e["trace_id"] = sc.TraceID().String()
	e["span_id"] = sc.SpanID().String()
	e["parent_span_id"] = ""
	if parent := s.Parent(); parent.HasSpanID() {
		e["parent_span_id"] = parent.SpanID().String()
	}
	e["name"] = s.Name()
	spanKind := s.SpanKind()
	if spanKind == trace.SpanKindUnspecified {
		spanKind = trace.SpanKindInternal
	}
	e["kind"] = spanKind.String()
	if attrs := p.allowedAttrs(s.Attributes()); attrs != "" {
		e["attrs"] = attrs
	}
	return e
}

// allowedAttrs is the JSON of the allowed attributes, or "" when there are none or they are too big.
func (p *Processor) allowedAttrs(attrs []attribute.KeyValue) string {
	if len(p.allowed) == 0 {
		return ""
	}
	kept := map[string]any{}
	for _, a := range attrs {
		if slices.Contains(p.allowed, a.Key) {
			kept[string(a.Key)] = a.Value.AsInterface()
		}
	}
	if len(kept) == 0 {
		return ""
	}
	b, err := json.Marshal(kept)
	if err != nil || len(b) > maxAttrBytes {
		return ""
	}
	return string(b)
}

func (p *Processor) enqueue(e event) {
	if p.stopped.Load() {
		return
	}
	select {
	case p.events <- e:
	default:
		p.dropped.Add(1)
	}
}

func (p *Processor) run(ctx context.Context) {
	defer close(p.done)
	defer func() {
		if err := p.client.Close(); err != nil {
			p.logger.WarnContext(ctx, "live events: closing redis client", "error", err)
		}
	}()
	ticker := time.NewTicker(p.heartbeat)
	defer ticker.Stop()
	p.beat(ctx)
	for {
		select {
		case e := <-p.events:
			p.send(ctx, p.batch(e))
		case <-ticker.C:
			p.beat(ctx)
		case ack := <-p.flushes:
			p.drain(ctx)
			close(ack)
		case <-p.stop:
			p.drain(ctx)
			return
		}
	}
}

func (p *Processor) beat(ctx context.Context) {
	e := p.base("heartbeat", time.Now())
	e["dropped"] = strconv.FormatInt(p.dropped.Load(), 10)
	p.send(ctx, []event{e})
}

func (p *Processor) batch(first event) []event {
	batch := []event{first}
	for len(batch) < batchSize {
		select {
		case e := <-p.events:
			batch = append(batch, e)
		default:
			return batch
		}
	}
	return batch
}

// drain sends what is buffered now; events that arrive meanwhile may wait.
func (p *Processor) drain(ctx context.Context) {
	for n := len(p.events); n > 0 && ctx.Err() == nil; {
		batch := p.batch(<-p.events)
		n -= len(batch)
		p.send(ctx, batch)
	}
}

func (p *Processor) send(ctx context.Context, batch []event) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	pipe := p.client.Pipeline()
	for _, e := range batch {
		pipe.XAdd(ctx, &redis.XAddArgs{Stream: p.stream, MaxLen: p.maxLen, Approx: true, Values: map[string]any(e)})
	}
	cmds, err := pipe.Exec(ctx)
	if err == nil {
		return
	}
	var lost int64
	for _, cmd := range cmds {
		if cmd.Err() != nil && batch[0]["type"] != "heartbeat" {
			lost++
		}
	}
	p.dropped.Add(lost)
	if now := time.Now(); now.Sub(p.warned) >= warnInterval {
		p.warned = now
		p.logger.WarnContext(ctx, "live events: publish failed", "error", err, "dropped_total", p.dropped.Load())
	}
}
