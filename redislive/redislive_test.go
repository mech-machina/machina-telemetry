package redislive

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func setup(t *testing.T, url string, opts ...Option) (*Processor, trace.Tracer) {
	t.Helper()
	p, err := New(url, "svc", discard, opts...)
	if err != nil {
		t.Fatal(err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = tp.Shutdown(ctx)
	})
	return p, tp.Tracer("test")
}

func entries(t *testing.T, m *miniredis.Miniredis, kind string) []map[string]string {
	t.Helper()
	stream, err := m.Stream(defaultStream)
	if err != nil {
		return nil
	}
	var out []map[string]string
	for _, e := range stream {
		fields := map[string]string{}
		for i := 0; i+1 < len(e.Values); i += 2 {
			fields[e.Values[i]] = e.Values[i+1]
		}
		if fields["type"] == kind {
			out = append(out, fields)
		}
	}
	return out
}

func TestPublishesStartBeforeEndThenEnd(t *testing.T) {
	m := miniredis.RunT(t)
	p, tracer := setup(t, "redis://"+m.Addr(), WithAttributes("keep"))

	ctx, parent := tracer.Start(context.Background(), "parent")
	_, child := tracer.Start(ctx, "child", trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("keep", "a"), attribute.String("secret", "b")))
	if err := p.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	started := entries(t, m, "span.started")
	if len(started) != 2 || len(entries(t, m, "span.ended")) != 0 {
		t.Fatalf("while open: started %v", started)
	}
	got := started[1]
	if got["name"] != "child" || got["kind"] != "client" || got["parent_span_id"] != started[0]["span_id"] ||
		got["attrs"] != `{"keep":"a"}` || got["service"] != "svc" || got["v"] != "1" {
		t.Errorf("start event: %v", got)
	}

	child.SetStatus(codes.Error, "password=hunter2")
	child.RecordError(context.Canceled)
	child.End()
	parent.End()
	if err := p.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	ended := entries(t, m, "span.ended")
	if len(ended) != 2 || ended[0]["status"] != "error" || ended[0]["duration_us"] == "" || ended[1]["status"] != "unset" {
		t.Fatalf("end events: %v", ended)
	}
	for _, v := range ended[0] {
		if v == "password=hunter2" {
			t.Error("status description published")
		}
	}
}

func TestHeartbeatReportsDrops(t *testing.T) {
	m := miniredis.RunT(t)
	m.SetError("down")
	p, tracer := setup(t, "redis://"+m.Addr(), func(p *Processor) { p.heartbeat = 10 * time.Millisecond })
	_, span := tracer.Start(context.Background(), "lost")
	span.End()
	if err := p.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.SetError("")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if beats := entries(t, m, "heartbeat"); len(beats) > 0 && beats[len(beats)-1]["dropped"] == "2" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no heartbeat with 2 drops: %v", entries(t, m, "heartbeat"))
}

func TestUnreachableRedisDoesNotBlockSpans(t *testing.T) {
	p, tracer := setup(t, "redis://10.255.255.1:6379")
	start := time.Now()
	for range 2 * bufferSize {
		_, span := tracer.Start(context.Background(), "s")
		span.End()
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("spans took %s", took)
	}
	if p.dropped.Load() == 0 {
		t.Error("overflow not counted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start = time.Now()
	if err := p.Shutdown(ctx); err == nil {
		t.Error("want deadline error")
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("shutdown took %s", took)
	}
}

func TestNewRejectsBadConfiguration(t *testing.T) {
	for name, call := range map[string]func() (*Processor, error){
		"url":     func() (*Processor, error) { return New("http://x", "svc", discard) },
		"service": func() (*Processor, error) { return New("redis://x", "", discard) },
		"logger":  func() (*Processor, error) { return New("redis://x", "svc", nil) },
		"stream":  func() (*Processor, error) { return New("redis://x", "svc", discard, WithStream("")) },
		"max len": func() (*Processor, error) { return New("redis://x", "svc", discard, WithMaxLen(0)) },
	} {
		if _, err := call(); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}
