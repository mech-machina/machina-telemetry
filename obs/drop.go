package obs

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Reason is why work was dropped. It is a metric attribute, so declare a small fixed set.
type Reason string

// The reasons a [Queue] drops work.
const (
	ReasonQueueFull Reason = "queue_full"
	ReasonShutdown  Reason = "shutdown"
)

const keyReason = "reason"

// Drop counts work of operation that will not be done, and warns about it at a limited rate.
func (s *Scope) Drop(ctx context.Context, operation string, reason Reason, attrs ...slog.Attr) {
	s.metrics.dropped.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
		attribute.String(keyOperation, operation), attribute.String(keyReason, string(reason))))
	suppressed, isAllowed := s.drops.allow(dropKey{operation, reason}, time.Now())
	if !isAllowed {
		return
	}
	s.log(ctx, slog.LevelWarn, "work dropped", operation, attrs,
		slog.String(keyReason, string(reason)), slog.Int("suppressed", suppressed))
}

type dropKey struct {
	operation string
	reason    Reason
}

type dropState struct {
	logged     time.Time
	suppressed int
}

// dropLimiter allows one warning per interval for each key.
type dropLimiter struct {
	interval time.Duration

	mu     sync.Mutex
	states map[dropKey]dropState
}

func newDropLimiter(interval time.Duration) *dropLimiter {
	return &dropLimiter{interval: interval, states: map[dropKey]dropState{}}
}

// allow reports whether to warn now, and how many drops went unwarned since the last warning.
func (l *dropLimiter) allow(key dropKey, now time.Time) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	state, isSeen := l.states[key]
	if isSeen && now.Sub(state.logged) < l.interval {
		state.suppressed++
		l.states[key] = state
		return 0, false
	}
	l.states[key] = dropState{logged: now}
	return state.suppressed, true
}
