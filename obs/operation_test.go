package obs_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"testing"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/mech-machina/machina-telemetry/obs"
)

// R1, R2.
func TestOperationOutcomes(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		outcome   string
		errorType string
		status    codes.Code
	}{
		{"success", nil, "ok", "", codes.Unset},
		{"plain error", errors.New("boom"), "error", "_OTHER", codes.Error},
		{"typed error", fmt.Errorf("read: %w", &customError{}), "error", "*obs_test.customError", codes.Error},
		{"deadline", fmt.Errorf("q: %w", context.DeadlineExceeded), "timeout", "timeout", codes.Error},
		{"canceled", context.Canceled, "canceled", "canceled", codes.Error},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, slog.LevelDebug)
			ctx, op := h.scope.Start(context.Background(), "put_record")
			err := tt.err
			op.End(ctx, &err)
			op.End(ctx, &err) // a second call is ignored

			p := h.one(t, "operation.duration")
			want := map[string]string{"operation": "put_record", "outcome": tt.outcome}
			if tt.errorType != "" {
				want["error.type"] = tt.errorType
			}
			if p.count != 1 || !maps.Equal(p.attrs, want) {
				t.Errorf("duration = %d %v, want 1 %v", p.count, p.attrs, want)
			}
			spans := h.spans.Ended()
			if len(spans) != 1 || spans[0].Status().Code != tt.status {
				t.Errorf("spans = %d, status %v", len(spans), spans[0].Status())
			}
			// A synchronous failure is the caller's to log, and success is not logged unless enabled.
			if h.logs.String() != "" {
				t.Errorf("logs = %s", h.logs.String())
			}
		})
	}
}

type customError struct{}

func (*customError) Error() string { return "custom" }

// R1: the deferred form reads the named result.
func TestDeferredEndReadsResult(t *testing.T) {
	h := newHarness(t, slog.LevelInfo)
	run := func() (err error) {
		ctx, op := h.scope.Start(context.Background(), "op")
		defer op.End(ctx, &err)
		return errors.New("late")
	}
	if run() == nil {
		t.Fatal("no error")
	}
	if got := h.one(t, "operation.duration").attrs["outcome"]; got != "error" {
		t.Errorf("outcome = %s", got)
	}
}

// R3.
func TestOperationActive(t *testing.T) {
	h := newHarness(t, slog.LevelInfo)
	ctx, op := h.scope.Start(context.Background(), "op", obs.Bounded("transport", "mcp"))
	want := map[string]string{"operation": "op", "transport": "mcp"}
	if p := h.one(t, "operation.active"); p.value != 1 || !maps.Equal(p.attrs, want) {
		t.Errorf("active = %+v", p)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	op.End(ctx, nil)
	op.End(ctx, nil)
	if p := h.one(t, "operation.active"); p.value != 0 {
		t.Errorf("active after end = %+v", p)
	}
}

// A panic in flight is a failure, and still reaches the caller with its value.
func TestOperationPanic(t *testing.T) {
	h := newHarness(t, slog.LevelInfo)
	got := func() (p any) {
		defer func() { p = recover() }()
		ctx, op := h.scope.Start(context.Background(), "op")
		defer op.End(ctx, nil)
		panic("secret")
	}()
	if got != "secret" {
		t.Fatalf("recovered %v", got)
	}
	if p := h.one(t, "operation.duration"); p.attrs["outcome"] != "error" {
		t.Errorf("duration = %+v", p)
	}
	span := h.spans.Ended()[0]
	if span.Status().Code != codes.Error || span.Status().Description == "secret" {
		t.Errorf("status = %+v", span.Status())
	}
}

// R4.
func TestAttrsStayOffMetrics(t *testing.T) {
	h := newHarness(t, slog.LevelDebug, obs.WithSuccessLog(true))
	ctx, op := h.scope.Start(context.Background(), "op",
		obs.Attrs(slog.String("run", "r-1"), slog.Group("req", slog.Int("size", 7))),
		obs.Bounded("transport", "mcp"))
	op.End(ctx, nil)

	for _, name := range []string{"operation.duration", "operation.active"} {
		keys := slices.Sorted(maps.Keys(h.one(t, name).attrs))
		if slices.Contains(keys, "run") || slices.Contains(keys, "req.size") || !slices.Contains(keys, "transport") {
			t.Errorf("%s keys = %v", name, keys)
		}
	}
	got := map[string]string{}
	for _, kv := range h.spans.Ended()[0].Attributes() {
		got[string(kv.Key)] = kv.Value.String()
	}
	want := map[string]string{"run": "r-1", "req.size": "7", "transport": "mcp", "operation": "op"}
	if !maps.Equal(got, want) {
		t.Errorf("span attrs = %v, want %v", got, want)
	}
	records := h.records(t, "operation done")
	if len(records) != 1 || records[0]["run"] != "r-1" || records[0]["transport"] != "mcp" || records[0]["level"] != "DEBUG" {
		t.Errorf("success log = %v", records)
	}
}

// R5.
func TestDetachedOperation(t *testing.T) {
	h := newHarness(t, slog.LevelInfo)
	originCtx, origin := h.scope.Start(context.Background(), "origin")
	link := origin.Link()
	ctx, op := h.scope.Start(context.WithoutCancel(originCtx), "deliver", obs.Detached(link))
	origin.End(originCtx, nil)
	err := errors.New("no route")
	op.End(ctx, &err)

	sc := op.Span().SpanContext()
	if sc.TraceID() == link.SpanContext.TraceID() || trace.SpanContextFromContext(ctx).SpanID() != sc.SpanID() {
		t.Errorf("detached trace = %s, origin %s", sc.TraceID(), link.SpanContext.TraceID())
	}
	ended := h.spans.Ended()
	links := ended[1].Links()
	if len(links) != 1 || !links[0].SpanContext.Equal(link.SpanContext) || ended[1].Parent().IsValid() {
		t.Errorf("links = %+v, parent %v", links, ended[1].Parent())
	}
	records := h.records(t, "operation failed")
	if len(records) != 1 || records[0]["level"] != "ERROR" || records[0]["error"] != "no route" {
		t.Errorf("logs = %v", records)
	}
}
