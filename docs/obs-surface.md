# `obs` surface

Input to the spec `superpowers/specs/2027-01-01-obs-design.md`. Not compiled.

```go
// Package obs instruments operations, dependency calls, queues and pools.
package obs

type Kind int    // KindOther (zero), KindRPC, KindHTTP, KindDB, KindEmbedded
type Reason string // ReasonQueueFull, ReasonShutdown; callers declare their own
type Buckets int // BucketsDefault (zero), BucketsFast, BucketsSlow
type Selector struct{ Key, Value string }

func New(name string, logger *slog.Logger, opts ...Option) (*Scope, error)
func WithBuckets(b Buckets) Option
func WithPayloads(selectors string) Option
func WithSuccessLog(enabled bool) Option
func WithDropLogInterval(d time.Duration) Option
func WithMeterProvider(p metric.MeterProvider) Option
func WithTracerProvider(p trace.TracerProvider) Option

func (s *Scope) Start(ctx context.Context, operation string, opts ...StartOption) (context.Context, *Op)
func Attrs(attrs ...slog.Attr) StartOption
func Bounded(key, value string) StartOption
func Detached(link trace.Link) StartOption

func (o *Op) End(ctx context.Context, err *error)
func (o *Op) Link() trace.Link
func (o *Op) Span() trace.Span
func (o *Op) Payload(ctx context.Context, body []byte, selectors ...Selector)

func (s *Scope) Drop(ctx context.Context, operation string, reason Reason, attrs ...slog.Attr)

func (s *Scope) Dependency(name string, kind Kind, timeout time.Duration, opts ...DependencyOption) (*Dependency, error)
func WithRetry(attempts int, retryable func(error) bool) DependencyOption
func WithClassifier(errorType func(error) string) DependencyOption
func (d *Dependency) Do(ctx context.Context, operation string, call func(context.Context) error) error

func NewQueue[T any](s *Scope, name string, capacity int) (*Queue[T], error)
func (q *Queue[T]) Put(ctx context.Context, v T, attrs ...slog.Attr) bool
func (q *Queue[T]) Run(ctx context.Context, workers int, handle func(context.Context, T) error) error
func (q *Queue[T]) Close() error

type PoolStats struct {
	InUse, Idle, Max int
	Waits, Timeouts  int64
	WaitTime         time.Duration
}

func (s *Scope) RegisterPool(name string, stats func() PoolStats) (io.Closer, error)
```
