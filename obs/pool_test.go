package obs_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/mech-machina/machina-telemetry/obs"
)

// R11.
func TestRegisterPool(t *testing.T) {
	h := newHarness(t, slog.LevelInfo)
	closer, err := h.scope.RegisterPool("pg", func() obs.PoolStats {
		return obs.PoolStats{InUse: 2, Idle: 3, Max: 10, Waits: 4, Timeouts: 1, WaitTime: 1500 * time.Millisecond}
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{
		"pool.connections.in_use": 2, "pool.connections.idle": 3, "pool.connections.max": 10,
		"pool.waits": 4, "pool.timeouts": 1, "pool.wait.duration": 1.5,
	}
	for name, value := range want {
		if p := h.one(t, name); p.value != value || p.attrs["pool"] != "pg" {
			t.Errorf("%s = %+v, want %v", name, p, value)
		}
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	for name := range want {
		if points := h.points(t, name); len(points) != 0 {
			t.Errorf("%s still reported: %+v", name, points)
		}
	}
	if _, err := h.scope.RegisterPool("", nil); err == nil {
		t.Error("empty registration accepted")
	}
}

// R15.
func TestHistogramBuckets(t *testing.T) {
	tests := []struct {
		name        string
		buckets     obs.Buckets
		first, last float64
	}{
		{"default", obs.BucketsDefault, .005, 10},
		{"fast", obs.BucketsFast, .0001, 1},
		{"slow", obs.BucketsSlow, .1, 300},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, slog.LevelInfo, obs.WithBuckets(tt.buckets))
			ctx, op := h.scope.Start(context.Background(), "op")
			op.Payload(ctx, []byte("x"))
			op.End(ctx, nil)
			d := newDependency(t, h)
			if err := d.Do(ctx, "get", func(context.Context) error { return nil }); err != nil {
				t.Fatal(err)
			}
			q := newQueue(t, h, 1)
			q.Put(ctx, 1)
			runCtx, cancel := context.WithCancel(ctx)
			if err := q.Run(runCtx, 1, func(context.Context, int) error { cancel(); return nil }); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"operation.duration", "dependency.call.duration", "queue.wait.duration"} {
				bounds := h.points(t, name)[0].bounds
				if bounds[0] != tt.first || bounds[len(bounds)-1] != tt.last {
					t.Errorf("%s bounds = %v", name, bounds)
				}
			}
			if bounds := h.one(t, "payload.size").bounds; bounds[0] != 256 {
				t.Errorf("payload bounds = %v", bounds)
			}
		})
	}
}
