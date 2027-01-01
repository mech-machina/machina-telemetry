// Package obs instruments operations, dependency calls, queues and connection pools with one call at
// the start and one at the end, recording spans, metrics and logs through a *slog.Logger and the
// OpenTelemetry API. Libraries may import it: it needs no SDK, no exporter and no setup package.
//
// [New] returns a [Scope]. [Scope.Start] begins an [Op], ended with [Op.End], usually deferred with a
// pointer to the named error result. [Scope.Dependency] wraps calls to an external dependency with a
// deadline and optional retries. [NewQueue] builds a bounded in-process queue whose consumers run
// inside [Queue.Run]. [Scope.RegisterPool] reports a connection pool, and [Scope.Drop] counts work
// that was given up.
//
// Only attributes declared with [Bounded] reach metrics; those declared with [Attrs] go to spans and
// logs. An operation that fails synchronously is not logged, because its caller handles the error. A
// [Detached] operation, including each item a queue consumes, logs its own failure.
//
// Error strings are put on spans and logs as they are, so a caller must not build them from payloads.
// Payloads are logged only through [Op.Payload], for the selectors given to [WithPayloads]. Such a
// record is handed to the logger's handler directly, so it is written even when the logger's level is
// Info; a handler that filters by level inside Handle (such as slog.NewMultiHandler) still drops it.
package obs
