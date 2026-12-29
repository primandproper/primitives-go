package distributedlock

import (
	"context"
	stderrors "errors"
	"fmt"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/panicking"
	"github.com/primandproper/primitives-go/v3/retry"
)

const (
	// DefaultScopedLockTTL is the TTL the generic scoped adapter passes to
	// Acquire when WithScopedLockTTL is not supplied.
	DefaultScopedLockTTL = 30 * time.Second
	// DefaultScopedPollInterval is how long the generic scoped adapter waits
	// before its first re-try of a contended WithLock acquisition, when
	// WithScopedPollInterval is not supplied. Subsequent waits grow from here.
	DefaultScopedPollInterval = 100 * time.Millisecond
	// DefaultScopedPollBackoff is the factor each successive contended wait is
	// multiplied by, when WithScopedPollBackoff is not supplied.
	DefaultScopedPollBackoff = 2.0
	// DefaultScopedMaxPollInterval caps the grown wait, when
	// WithScopedPollBackoff is not supplied. It bounds how long a waiter can
	// sit idle after the lock actually frees, which is the cost backoff trades
	// against reduced load on the underlying store.
	DefaultScopedMaxPollInterval = time.Second

	// autoRefreshDivisor is the share of the TTL WithAutoRefresh waits between
	// refreshes. A third leaves room for one refresh to fail and the next to
	// succeed before the lock lapses.
	autoRefreshDivisor = 3

	// scopedServiceName names the adapter's spans, logger, and metrics. It is
	// deliberately provider-agnostic: a dashboard built on scoped_lock_* works
	// whether the wrapped Locker is redis or memory.
	scopedServiceName = "scoped_lock"
)

// ScopedLocker runs a function while holding a named lock, releasing the lock
// when the function returns — including on panic. It is the surface most lock
// consumers actually want (singleton chores, janitor election, migration
// serialization): there is no handle to carry, no TTL bookkeeping, and no way
// to forget Release.
//
// Obtain one natively from a provider that supports scoped execution (the
// postgres provider's transaction-scoped implementation), or wrap any Locker
// with NewScopedLocker.
type ScopedLocker interface {
	// WithLock blocks until the lock named key is acquired (or ctx is done),
	// runs fn while holding it, and releases on return. fn's error is
	// returned to the caller.
	//
	// fn's context carries the held lock's fencing token, which
	// TokenFromContext reads. The same holds for TryWithLock. The token is zero
	// where the lock has none, as with WithoutFencing.
	WithLock(ctx context.Context, key string, fn func(ctx context.Context) error) error
	// TryWithLock never waits: if the lock is currently held elsewhere it
	// returns (false, nil) without running fn. Otherwise it runs fn under the
	// lock and returns (true, fn's error). An acquisition-infrastructure
	// failure returns (false, err).
	TryWithLock(ctx context.Context, key string, fn func(ctx context.Context) error) (bool, error)
}

// ScopedOption configures the generic scoped adapter returned by
// NewScopedLocker.
type ScopedOption func(*PollingScopedLocker)

// WithScopedLockTTL sets the TTL the adapter passes to Acquire. The TTL must
// comfortably exceed fn's worst-case duration unless WithAutoRefresh is set: if
// the underlying lock expires while fn is still running, mutual exclusion is no
// longer guaranteed, and the implicit release will surface ErrLockNotHeld in the returned error — and
// increment the scoped_lock_release_failures counter, which is the signal to
// alert on.
func WithScopedLockTTL(ttl time.Duration) ScopedOption {
	return func(s *PollingScopedLocker) {
		s.ttl = ttl
	}
}

// WithAutoRefresh keeps the lock alive for as long as fn runs: a watchdog
// refreshes it at a third of the TTL, so the TTL bounds how long a crashed
// holder blocks others rather than how long fn may take.
//
// When the lock is lost, the context fn runs under is canceled with a cause
// satisfying errors.Is(context.Cause(ctx), ErrLockLost), and WithLock and
// TryWithLock return an error that satisfies it too, whatever fn returned. The
// lock counts as lost when a refresh reports ErrLockNotHeld, or when no refresh
// has succeeded for a full TTL, since by then the store may have given the key
// to somebody else. Any other refresh failure is retried until then.
//
// Refreshing continues after the caller's own context is canceled, until fn
// returns, so fn's cleanup still runs under the lock. When fn returns, WithLock
// waits for a refresh already in flight before releasing.
func WithAutoRefresh() ScopedOption {
	return func(s *PollingScopedLocker) {
		s.autoRefresh = true
	}
}

// WithoutFencing takes locks through AcquireUnfenced where the wrapped Locker is
// an UnfencedLocker, so that locking a key leaves nothing behind in the backend.
// Any other Locker is acquired from as usual.
//
// It suits a caller that locks an unbounded set of keys and never reads the
// token. fn must not use TokenFromContext: under an UnfencedLocker the token it
// reports is always zero.
func WithoutFencing() ScopedOption {
	return func(s *PollingScopedLocker) {
		s.unfenced = true
	}
}

// WithScopedPollInterval sets the first wait WithLock takes after a contended
// acquisition; later waits grow from it per WithScopedPollBackoff. It must be
// positive — a non-positive interval would turn the wait into a spin, since
// clock.Sleep returns immediately for a non-positive duration — and
// NewScopedLocker rejects it. TryWithLock never polls.
func WithScopedPollInterval(interval time.Duration) ScopedOption {
	return func(s *PollingScopedLocker) {
		s.pollInterval = interval
	}
}

// WithScopedPollBackoff sets how the contended wait grows: each successive
// wait is multiplied by factor and clamped to maxInterval.
//
// Backoff exists because a fixed poll interval makes N waiters on one key a
// thundering herd against the underlying store — N/interval requests per
// second for as long as the holder runs, none of which can succeed. Growing
// the interval trades a bounded amount of post-release latency (at most
// maxInterval, and on average less because of the jitter) for a large drop in
// that load.
//
// factor must be at least 1 and maxInterval at least the poll interval;
// NewScopedLocker rejects anything else. A factor of exactly 1 disables growth
// and restores a fixed interval, still jittered.
func WithScopedPollBackoff(factor float64, maxInterval time.Duration) ScopedOption {
	return func(s *PollingScopedLocker) {
		s.pollBackoff = factor
		s.maxPollInterval = maxInterval
	}
}

// WithScopedRand replaces the source of randomness that spreads contended
// waiters apart. fn must return a value in [0,1]; the adapter sleeps for half
// the current interval plus that fraction of the other half, so waiters that
// started together do not re-collide on every round.
//
// The default draws from math/rand/v2 and needs no seeding. Tests wanting a
// fixed schedule can pass func() float64 { return 1 }, which yields exactly
// the un-jittered interval. A nil fn is ignored.
func WithScopedRand(fn retry.Rand) ScopedOption {
	return func(s *PollingScopedLocker) {
		if fn != nil {
			s.rand = fn
		}
	}
}

// WithScopedClock swaps the clock used for contention polling. Tests
// generally do not need it: under testing/synctest the default clock already
// runs on bubble time, so WithLock's waiting is deterministic and instant.
func WithScopedClock(c clock.Clock) ScopedOption {
	return func(s *PollingScopedLocker) {
		if c != nil {
			s.clock = c
		}
	}
}

// WithLogger attaches a logger. An absent logger logs nowhere.
func WithLogger(logger logging.Logger) ScopedOption {
	return func(s *PollingScopedLocker) {
		s.logger = logger
	}
}

// WithTracerProvider attaches a tracer provider, enabling spans on every
// scoped-lock operation. An absent tracer provider traces nowhere.
func WithTracerProvider(tracerProvider tracing.Provider) ScopedOption {
	return func(s *PollingScopedLocker) {
		s.tracerProvider = tracerProvider
	}
}

// WithMetricsProvider attaches a metrics provider for the scoped_lock_*
// counters and histograms. An absent provider records nothing.
func WithMetricsProvider(metricsProvider metrics.Provider) ScopedOption {
	return func(s *PollingScopedLocker) {
		s.metricsProvider = metricsProvider
	}
}

// PollingScopedLocker adapts a Locker into a ScopedLocker: acquire, run,
// release. It waits for a contended lock by polling Acquire, which is what
// distinguishes it from a provider that waits natively.
//
// It is exported, and returned by NewScopedLocker, so a caller can depend on the
// adapter it built rather than on the ScopedLocker seam.
type PollingScopedLocker struct {
	o11y            observability.Observer
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	locker          Locker
	clock           clock.Clock
	// jitter spreads waiters that started together, so they do not re-collide
	// on every round. retry.Equal — half the interval, plus a random share of
	// the other half — rather than retry.Full, which can draw a near-zero wait
	// and turn a backing-off poller back into a hot one.
	jitter          retry.Jitter
	rand            retry.Rand
	acquireCounter  metrics.Int64Counter
	contendCounter  metrics.Int64Counter
	errCounter      metrics.Int64Counter
	releaseFailures metrics.Int64Counter
	latencyHist     metrics.Float64Histogram
	waitHist        metrics.Float64Histogram
	ttl             time.Duration
	pollInterval    time.Duration
	maxPollInterval time.Duration
	pollBackoff     float64
	autoRefresh     bool
	unfenced        bool
}

// grow advances the contended wait toward maxPollInterval. It is computed
// stepwise rather than as pollInterval*factor^n so a long wait cannot overflow
// the duration.
func (s *PollingScopedLocker) grow(interval time.Duration) time.Duration {
	grown := time.Duration(float64(interval) * s.pollBackoff)
	if grown < interval {
		// Overflowed past the duration's range.
		return s.maxPollInterval
	}

	return min(grown, s.maxPollInterval)
}

var _ ScopedLocker = (*PollingScopedLocker)(nil)

// NewScopedLocker wraps any Locker in scoped execution. WithLock waits for a
// contended lock by polling Acquire (the Locker atom deliberately has no
// queueing of its own); providers with native waiting (postgres) ship their
// own ScopedLocker and don't need this adapter.
//
// The scoped surface emits the same telemetry whichever Locker backs it —
// attach the observability deps via WithLogger, WithTracerProvider, and
// WithMetricsProvider: the wrapped Locker's own Acquire/Release
// instrumentation describes individual attempts, while scoped_lock_*
// describes the whole acquire-run-release operation, including fn's duration
// and the time spent waiting.
func NewScopedLocker(locker Locker, opts ...ScopedOption) (*PollingScopedLocker, error) {
	if locker == nil {
		return nil, platformerrors.New("nil locker provided")
	}

	s := &PollingScopedLocker{
		locker: locker,
		clock:  clock.NewClock(),
		rand:   retry.DefaultRand,

		ttl:             DefaultScopedLockTTL,
		pollInterval:    DefaultScopedPollInterval,
		maxPollInterval: DefaultScopedMaxPollInterval,
		pollBackoff:     DefaultScopedPollBackoff,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}

	s.jitter = retry.Equal(s.rand)

	// The TTL is fixed for this locker's lifetime and every operation it reports
	// on is bounded by it, so it is stated here rather than at each Begin.
	s.o11y = observability.NewObserverWithValues(scopedServiceName, s.logger, s.tracerProvider,
		map[string]any{keys.LockTTLKey: s.ttl})

	mp := metrics.EnsureMetricsProvider(s.metricsProvider)

	var err error

	s.acquireCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_acquires", scopedServiceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating acquire counter")
	}
	s.contendCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_contended", scopedServiceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating contention counter")
	}
	s.errCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_errors", scopedServiceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating error counter")
	}
	s.releaseFailures, err = mp.NewInt64Counter(fmt.Sprintf("%s_release_failures", scopedServiceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating release failure counter")
	}
	s.latencyHist, err = mp.NewFloat64Histogram(fmt.Sprintf("%s_latency_ms", scopedServiceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating latency histogram")
	}
	s.waitHist, err = mp.NewFloat64Histogram(fmt.Sprintf("%s_wait_ms", scopedServiceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating wait histogram")
	}

	// Validated here rather than in the options, which cannot report an error.
	// A non-positive poll interval is the dangerous one: clock.Sleep returns
	// immediately for it, so WithLock would spin on a contended lock instead
	// of waiting.
	switch {
	case s.pollInterval <= 0:
		return nil, platformerrors.Newf("scoped poll interval must be positive, got %s", s.pollInterval)
	case s.pollBackoff < 1:
		return nil, platformerrors.Newf("scoped poll backoff factor must be at least 1, got %v", s.pollBackoff)
	case s.maxPollInterval < s.pollInterval:
		return nil, platformerrors.Newf("scoped max poll interval (%s) must be at least the poll interval (%s)", s.maxPollInterval, s.pollInterval)
	case s.autoRefresh && s.ttl < autoRefreshDivisor:
		// A third of it is no interval at all, so the watchdog would spin.
		return nil, platformerrors.Wrapf(ErrInvalidTTL, "scoped lock TTL %s is too short to refresh automatically", s.ttl)
	}

	return s, nil
}

// WithLock implements ScopedLocker, waiting for a contended lock by polling.
func (s *PollingScopedLocker) WithLock(ctx context.Context, key string, fn func(ctx context.Context) error) error {
	ctx, op := s.o11y.Begin(ctx, observability.WithValue(keys.LockKeyKey, key))
	defer op.End()

	defer op.Time(ctx, s.clock, s.latencyHist)()

	// The wait is its own measurement, ending when the lock is acquired rather
	// than when fn returns: scoped_lock_latency_ms is the whole operation and
	// scoped_lock_wait_ms is the part of it spent not holding the lock.
	recordWait := op.Time(ctx, s.clock, s.waitHist)

	// polls counts contended attempts. Contention is counted once per call
	// rather than once per poll, so scoped_lock_contended means the same thing
	// here as it does for the natively-waiting postgres implementation; the
	// depth of the wait is carried by scoped_lock_wait_ms and the span's
	// lock.polls attribute instead.
	var polls int
	wait := s.pollInterval
	for {
		leasedAt := s.clock.Now()
		held, err := s.acquire(ctx, key)
		if err == nil {
			if polls > 0 {
				s.contendCounter.Add(ctx, 1)
				op.SpanOnly("lock.polls", polls)
			}
			recordWait()
			s.acquireCounter.Add(ctx, 1)

			return s.run(ctx, op, held, leasedAt, fn)
		}
		if !stderrors.Is(err, ErrLockNotAcquired) {
			s.errCounter.Add(ctx, 1)

			return op.Error(err, "acquiring scoped lock")
		}

		polls++

		if sleepErr := s.clock.Sleep(ctx, s.jitter(wait)); sleepErr != nil {
			// Giving up still counts as contention — the caller waited and lost
			// — but a canceled or expired context is the caller's deadline
			// arriving, not an infrastructure failure, so it is traced without
			// incrementing the error counter.
			s.contendCounter.Add(ctx, 1)
			op.SpanOnly("lock.polls", polls)

			return op.Error(sleepErr, "waiting for scoped lock")
		}

		wait = s.grow(wait)
	}
}

// TryWithLock implements ScopedLocker.
func (s *PollingScopedLocker) TryWithLock(ctx context.Context, key string, fn func(ctx context.Context) error) (bool, error) {
	ctx, op := s.o11y.Begin(ctx, observability.WithValue(keys.LockKeyKey, key))
	defer op.End()

	defer op.Time(ctx, s.clock, s.latencyHist)()

	leasedAt := s.clock.Now()
	held, err := s.acquire(ctx, key)
	if stderrors.Is(err, ErrLockNotAcquired) {
		s.contendCounter.Add(ctx, 1)

		return false, nil
	}
	if err != nil {
		s.errCounter.Add(ctx, 1)

		return false, op.Error(err, "trying scoped lock")
	}

	s.acquireCounter.Add(ctx, 1)

	return true, s.run(ctx, op, held, leasedAt, fn)
}

// acquire makes one attempt at the lock, without a fencing token if
// WithoutFencing asked for that and the wrapped Locker offers it.
func (s *PollingScopedLocker) acquire(ctx context.Context, key string) (Lock, error) {
	if s.unfenced {
		if unfenced, ok := s.locker.(UnfencedLocker); ok {
			return unfenced.AcquireUnfenced(ctx, key, s.ttl)
		}
	}

	return s.locker.Acquire(ctx, key, s.ttl)
}

// run executes fn and releases held afterward, panics included. The release
// uses a non-cancelable context so a canceled caller can't strand the lock
// until TTL expiry.
//
// A release failure is the package's most consequential event: ErrLockNotHeld
// here means the TTL elapsed while fn was still running, so mutual exclusion
// was not actually held for fn's full duration. It is logged at error level,
// attached to the span, and counted separately from acquisition errors rather
// than only being folded into the returned error, which a caller may never
// inspect.
//
// leasedAt is when the acquisition was sent, which is the earliest the lock's
// TTL can have started.
func (s *PollingScopedLocker) run(ctx context.Context, op observability.Operation, held Lock, leasedAt time.Time, fn func(ctx context.Context) error) (err error) {
	defer func() {
		releaseErr := held.Release(context.WithoutCancel(ctx))
		if releaseErr == nil {
			return
		}

		s.releaseFailures.Add(ctx, 1)
		if stderrors.Is(releaseErr, ErrLockNotHeld) {
			op.Acknowledge(releaseErr, "scoped lock expired before fn returned: mutual exclusion was not held for the full call")
		} else {
			op.Acknowledge(releaseErr, "releasing scoped lock")
		}

		err = platformerrors.Join(err, platformerrors.Wrap(releaseErr, "releasing scoped lock"))
	}()

	ctx = ContextWithToken(ctx, held.Token())

	if s.autoRefresh {
		return s.runRefreshed(ctx, op, held, leasedAt, fn)
	}

	return fn(ctx)
}

// runRefreshed executes fn with a watchdog refreshing held alongside it.
//
// Lock handles are not goroutine-safe, so held is handed over rather than
// shared: the watchdog has it from here until the deferred receive below, which
// also runs when fn panics, and only then does run release it.
func (s *PollingScopedLocker) runRefreshed(ctx context.Context, op observability.Operation, held Lock, leasedAt time.Time, fn func(ctx context.Context) error) (err error) {
	fnCtx, cancelFn := context.WithCancelCause(ctx)
	watchCtx, stopWatching := context.WithCancel(context.WithoutCancel(ctx))

	watched := make(chan error, 1)
	go func() {
		lossErr := s.keepRefreshed(watchCtx, op, held, leasedAt)
		if lossErr != nil {
			cancelFn(lossErr)
		}
		watched <- lossErr
	}()

	defer func() {
		stopWatching()
		lossErr := <-watched
		cancelFn(nil)

		if lossErr != nil {
			op.Acknowledge(lossErr, "scoped lock lost while fn was running")
			err = platformerrors.Join(err, lossErr)
		}
	}()

	return fn(fnCtx)
}

// keepRefreshed refreshes held until ctx is done, returning nil, or until the
// lock is lost, returning an error that satisfies ErrLockLost.
func (s *PollingScopedLocker) keepRefreshed(ctx context.Context, op observability.Operation, held Lock, leasedAt time.Time) error {
	interval := s.ttl / autoRefreshDivisor
	expires := leasedAt.Add(s.ttl)

	var refreshErr error
	for {
		remaining := expires.Sub(s.clock.Now())
		if remaining <= 0 {
			return platformerrors.Join(ErrLockLost, platformerrors.Wrap(refreshErr, "no refresh succeeded within the lock's TTL"))
		}

		if s.clock.Sleep(ctx, min(interval, remaining)) != nil {
			return nil //nolint:nilerr // Sleep only fails once ctx is done, which means fn returned with the lock still held
		}

		startedAt := s.clock.Now()
		remaining = expires.Sub(startedAt)
		if remaining <= 0 {
			continue
		}

		refreshErr = s.refresh(ctx, held, min(interval, remaining))
		switch {
		case refreshErr == nil:
			expires = startedAt.Add(s.ttl)
		case stderrors.Is(refreshErr, ErrLockNotHeld):
			return platformerrors.Join(ErrLockLost, refreshErr)
		default:
			op.Acknowledge(refreshErr, "refreshing scoped lock")
		}
	}
}

// refresh extends held once, giving up after timeout.
//
// It ignores ctx's cancellation, which only means fn has returned. Interrupting
// a refresh on the wire can cost the connection the lock lives on, which would
// turn a clean finish into a lost lock. A panicking Lock is contained because on
// this goroutine it would take the process down.
func (s *PollingScopedLocker) refresh(ctx context.Context, held Lock, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	return panicking.Contain(func() error {
		return held.Refresh(ctx, s.ttl)
	})
}
