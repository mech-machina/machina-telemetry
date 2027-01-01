package obs_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/mech-machina/machina-telemetry/obs"
)

var (
	errBusy  = errors.New("busy")
	errFatal = errors.New("fatal")
)

func newDependency(t *testing.T, h *harness, opts ...obs.DependencyOption) *obs.Dependency {
	t.Helper()
	d, err := h.scope.Dependency("store", obs.KindDB, time.Second, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// R6.
func TestDependencyDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, slog.LevelInfo)
		d := newDependency(t, h)
		started := time.Now()
		// The client hides the context's error; the deadline still decides the outcome.
		err := d.Do(context.Background(), "select_user", func(ctx context.Context) error {
			<-ctx.Done()
			return errors.New("connection reset")
		})
		if err == nil || time.Since(started) != time.Second {
			t.Errorf("err = %v after %v", err, time.Since(started))
		}
		p := h.one(t, "dependency.call.duration")
		want := map[string]string{"dependency": "store", "operation": "select_user", "outcome": "timeout", "error.type": "timeout"}
		if p.count != 1 || p.value != 1 || !maps.Equal(p.attrs, want) {
			t.Errorf("duration = %+v", p)
		}
		span := h.spans.Ended()[0]
		if span.SpanKind() != trace.SpanKindClient || span.Status().Code != codes.Error {
			t.Errorf("span kind %v, status %v", span.SpanKind(), span.Status())
		}
		if h.logs.String() != "" {
			t.Errorf("logs = %s", h.logs.String())
		}
	})
}

// R7.
func TestDependencyRetry(t *testing.T) {
	retryBusy := obs.WithRetry(3, func(err error) bool { return errors.Is(err, errBusy) })
	tests := []struct {
		name     string
		opts     []obs.DependencyOption
		errs     []error
		attempts int
		want     error
		outcome  string
	}{
		{"not configured", nil, []error{errBusy}, 1, errBusy, "error"},
		{"retried to success", []obs.DependencyOption{retryBusy}, []error{errBusy, nil}, 2, nil, "ok"},
		{"not retryable", []obs.DependencyOption{retryBusy}, []error{errFatal}, 1, errFatal, "error"},
		{"exhausted", []obs.DependencyOption{retryBusy}, []error{errBusy, errBusy, errBusy}, 3, errBusy, "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, slog.LevelInfo)
			d := newDependency(t, h, tt.opts...)
			calls := 0
			err := d.Do(context.Background(), "get", func(context.Context) error {
				calls++
				return tt.errs[calls-1]
			})
			if !errors.Is(err, tt.want) || calls != tt.attempts {
				t.Errorf("err = %v after %d calls", err, calls)
			}
			if p := h.one(t, "dependency.attempts"); p.value != float64(tt.attempts) {
				t.Errorf("attempts = %v", p.value)
			}
			if p := h.one(t, "dependency.call.duration"); p.count != 1 || p.attrs["outcome"] != tt.outcome {
				t.Errorf("duration = %+v", p)
			}
			retries := h.records(t, "dependency retry")
			if len(retries) != tt.attempts-1 {
				t.Fatalf("retry logs = %v", retries)
			}
			for _, r := range retries {
				if r["level"] != "WARN" || r["error"] != "busy" {
					t.Errorf("retry log = %v", r)
				}
			}
		})
	}
}

func TestDependencyClassifierAndSuccessLog(t *testing.T) {
	h := newHarness(t, slog.LevelDebug, obs.WithSuccessLog(true))
	d := newDependency(t, h, obs.WithClassifier(func(err error) string {
		if errors.Is(err, errBusy) {
			return "busy"
		}
		return ""
	}))
	for _, want := range []error{errBusy, errFatal, nil} {
		if err := d.Do(context.Background(), "get", func(context.Context) error { return want }); !errors.Is(err, want) {
			t.Errorf("err = %v", err)
		}
	}
	got := map[string]bool{}
	for _, p := range h.points(t, "dependency.call.duration") {
		got[p.attrs["error.type"]] = true
	}
	if !maps.Equal(got, map[string]bool{"busy": true, "_OTHER": true, "": true}) {
		t.Errorf("error types = %v", got)
	}
	if len(h.records(t, "dependency call done")) != 1 {
		t.Errorf("logs = %s", h.logs.String())
	}
}

func TestDependencyRejectsBadConfig(t *testing.T) {
	h := newHarness(t, slog.LevelInfo)
	tests := []struct {
		name    string
		dep     string
		kind    obs.Kind
		timeout time.Duration
		opts    []obs.DependencyOption
	}{
		{"no name", "", obs.KindDB, time.Second, nil},
		{"no timeout", "d", obs.KindDB, 0, nil},
		{"unknown kind", "d", obs.Kind(99), time.Second, nil},
		{"no attempts", "d", obs.KindDB, time.Second, []obs.DependencyOption{obs.WithRetry(0, nil)}},
		{"no retryable", "d", obs.KindDB, time.Second, []obs.DependencyOption{obs.WithRetry(2, nil)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := h.scope.Dependency(tt.dep, tt.kind, tt.timeout, tt.opts...); err == nil {
				t.Error("no error")
			}
		})
	}
}
