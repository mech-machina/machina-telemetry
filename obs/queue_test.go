package obs_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mech-machina/machina-telemetry/obs"
)

func newQueue(t *testing.T, h *harness, capacity int) *obs.Queue[int] {
	t.Helper()
	q, err := obs.NewQueue[int](h.scope, "deliver", capacity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := q.Close(); err != nil {
			t.Error(err)
		}
	})
	return q
}

func (h *harness) dropped(t *testing.T) map[string]float64 {
	t.Helper()
	got := map[string]float64{}
	for _, p := range h.points(t, "work.dropped") {
		got[p.attrs["reason"]] = p.value
	}
	return got
}

// R8.
func TestPutRefusesWhenFullOrStopped(t *testing.T) {
	h := newHarness(t, slog.LevelInfo)
	q, err := obs.NewQueue[int](h.scope, "deliver", 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if !q.Put(ctx, 1) {
		t.Fatal("first put refused")
	}
	for range 3 {
		if q.Put(ctx, 2, slog.String("run", "r-2")) {
			t.Fatal("put into a full queue")
		}
	}
	if got := h.dropped(t); !maps.Equal(got, map[string]float64{"queue_full": 3}) {
		t.Errorf("dropped = %v", got)
	}
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
	if q.Put(ctx, 3) {
		t.Fatal("put into a stopped queue")
	}
	// The waiting item is dropped by Close and the last put by the stopped queue.
	if got := h.dropped(t); !maps.Equal(got, map[string]float64{"queue_full": 3, "shutdown": 2}) {
		t.Errorf("dropped = %v", got)
	}
	// One warning per interval for each operation and reason.
	warns := h.records(t, "work dropped")
	if len(warns) != 2 || warns[0]["reason"] != "queue_full" || warns[0]["run"] != "r-2" || warns[1]["reason"] != "shutdown" {
		t.Errorf("warnings = %v", warns)
	}
}

func TestDropWarningInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, slog.LevelInfo, obs.WithDropLogInterval(time.Minute))
		for range 3 {
			h.scope.Drop(context.Background(), "publish", obs.Reason("no_subscriber"))
		}
		time.Sleep(time.Minute)
		h.scope.Drop(context.Background(), "publish", obs.Reason("no_subscriber"))
		warns := h.records(t, "work dropped")
		if len(warns) != 2 || warns[0]["level"] != "WARN" || warns[1]["suppressed"] != float64(2) {
			t.Errorf("warnings = %v", warns)
		}
		if p := h.one(t, "work.dropped"); p.value != 4 || p.attrs["operation"] != "publish" {
			t.Errorf("dropped = %+v", p)
		}
	})
}

// R9.
func TestQueueMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, slog.LevelInfo)
		q := newQueue(t, h, 5)
		q.Put(context.Background(), 1)
		time.Sleep(2 * time.Second)
		q.Put(context.Background(), 2)
		time.Sleep(time.Second)

		for name, want := range map[string]float64{"queue.depth": 2, "queue.capacity": 5, "queue.oldest.age": 3} {
			if p := h.one(t, name); p.value != want || p.attrs["queue"] != "deliver" {
				t.Errorf("%s = %+v, want %v", name, p, want)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error)
		go func() { done <- q.Run(ctx, 1, func(context.Context, int) error { return nil }) }()
		synctest.Wait()
		if p := h.one(t, "queue.wait.duration"); p.count != 2 || p.value != 4 {
			t.Errorf("wait = %+v", p)
		}
		if p := h.one(t, "queue.oldest.age"); p.value != 0 {
			t.Errorf("empty queue age = %v", p.value)
		}
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

// A consumer is a detached operation linked to its producer, and logs its failure.
func TestConsumerOperation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, slog.LevelInfo)
		q := newQueue(t, h, 2)
		producerCtx, producer := h.scope.Start(context.Background(), "accept")
		q.Put(producerCtx, 7, slog.String("run", "r-7"))
		producer.End(producerCtx, nil)

		done := make(chan error)
		go func() {
			done <- q.Run(context.Background(), 1, func(context.Context, int) error { return errors.New("refused") })
		}()
		synctest.Wait()
		if err := q.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		consumer := h.spans.Ended()[1]
		if len(consumer.Links()) != 1 || !consumer.Links()[0].SpanContext.Equal(producer.Link().SpanContext) {
			t.Errorf("links = %+v", consumer.Links())
		}
		records := h.records(t, "operation failed")
		if len(records) != 1 || records[0]["level"] != "ERROR" || records[0]["error"] != "refused" || records[0]["run"] != "r-7" {
			t.Errorf("logs = %v", records)
		}
	})
}

// R10: everything not handled is counted, however the queue is stopped.
func TestStoppedQueueCountsUnhandled(t *testing.T) {
	stops := map[string]func(context.CancelFunc, *obs.Queue[int]) error{
		"context canceled": func(cancel context.CancelFunc, _ *obs.Queue[int]) error { cancel(); return nil },
		"closed":           func(_ context.CancelFunc, q *obs.Queue[int]) error { return q.Close() },
	}
	for name, stop := range stops {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, slog.LevelInfo)
				q := newQueue(t, h, 10)
				for i := range 5 {
					q.Put(context.Background(), i)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				release := make(chan struct{})
				handled := 0
				var mu sync.Mutex
				done := make(chan error)
				go func() {
					done <- q.Run(ctx, 2, func(context.Context, int) error {
						<-release
						mu.Lock()
						defer mu.Unlock()
						handled++
						return nil
					})
				}()
				synctest.Wait()
				if err := q.Run(ctx, 1, func(context.Context, int) error { return nil }); err == nil {
					t.Error("second Run accepted")
				}
				if err := stop(cancel, q); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("Run returned with handlers running")
				default:
				}
				if q.Put(context.Background(), 9) {
					t.Error("put accepted while stopping")
				}
				close(release)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				// Two in hand, three waiting and one refused.
				if got := h.dropped(t); handled != 2 || got["shutdown"] != 4 {
					t.Errorf("handled %d, dropped %v", handled, got)
				}
			})
		})
	}
}

func TestQueueConcurrentUse(t *testing.T) {
	h := newHarness(t, slog.LevelError)
	q := newQueue(t, h, 8)
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	handled, accepted := 0, 0
	done := make(chan error)
	go func() {
		done <- q.Run(ctx, 4, func(context.Context, int) error {
			mu.Lock()
			defer mu.Unlock()
			handled++
			return nil
		})
	}()
	var producers sync.WaitGroup
	for range 4 {
		producers.Go(func() {
			for i := range 200 {
				if q.Put(context.Background(), i) {
					mu.Lock()
					accepted++
					mu.Unlock()
				}
			}
		})
	}
	cancel()
	producers.Wait()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := h.dropped(t)
	if total := float64(handled) + got["shutdown"] + got["queue_full"]; total != 800 || handled > accepted {
		t.Errorf("handled %d, accepted %d, dropped %v", handled, accepted, got)
	}
}

func TestQueueRejectsBadConfig(t *testing.T) {
	h := newHarness(t, slog.LevelInfo)
	if _, err := obs.NewQueue[int](h.scope, "", 1); err == nil {
		t.Error("no name accepted")
	}
	if _, err := obs.NewQueue[int](h.scope, "q", 0); err == nil {
		t.Error("no capacity accepted")
	}
	if err := newQueue(t, h, 1).Run(context.Background(), 0, nil); err == nil {
		t.Error("no workers accepted")
	}
}
