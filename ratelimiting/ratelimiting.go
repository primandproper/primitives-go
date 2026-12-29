package ratelimiting

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	"golang.org/x/time/rate"
)

const inMemoryName = "in_memory_rate_limiter"

// ErrRateLimited reports that a limiter refused an operation. Allow expresses a
// refusal as a Decision with a nil error because the caller is usually deciding
// what to do next; this sentinel exists for the callers that have to hand the
// refusal back as an error instead — an http.RoundTripper, for one, has nowhere
// else to put it. Callers branch on it with errors.Is rather than on the
// Decision.
var ErrRateLimited = errors.New("rate limited")

// RateLimiter limits the rate of operations per key.
type RateLimiter interface {
	// Allow spends from key's allowance and reports the outcome. It spends one
	// token unless WithCost says otherwise. A refusal is a Decision, not an
	// error; an error means the limiter could not decide.
	Allow(ctx context.Context, key string, opts ...AllowOption) (Decision, error)
	// Close releases whatever the limiter holds.
	Close() error
}

var _ RateLimiter = (*InMemoryRateLimiter)(nil)

// InMemoryRateLimiter is the process-local RateLimiter, backed by a token
// bucket per key. It is exported, and returned by NewInMemoryRateLimiter, so a
// caller who has chosen it can depend on that choice rather than on the
// interface every limiter shares.
type InMemoryRateLimiter struct {
	o11y                   observability.Observer
	clock                  clock.Clock
	allowedCounter         metrics.Int64Counter
	rejectedCounter        metrics.Int64Counter
	idleEvictedCounter     metrics.Int64Counter
	capacityEvictedCounter metrics.Int64Counter
	limitersGauge          metrics.Int64Gauge
	stop                   chan struct{}
	done                   chan struct{}
	limiters               sync.Map
	// tracked is how many keys limiters holds. sync.Map cannot be asked its
	// size, and the bound has to be checked on the insert that crosses it
	// rather than at the next sweep — a burst of distinct keys inside one
	// window is exactly the case the bound exists for.
	tracked        atomic.Int64
	requestsPerSec float64
	burstSize      int
	maxLimiters    int
	idleTTL        time.Duration
	sweepInterval  time.Duration
	stopOnce       sync.Once
	// evicting admits one capacity eviction at a time. A pass is a full scan,
	// and a caller that finds one already running has nothing to add by
	// starting a second: the running pass will free the same slots.
	evicting sync.Mutex
}

// NewInMemoryRateLimiter returns a RateLimiter that uses per-key limiters in
// memory.
//
// The returned limiter owns a goroutine that reclaims the limiters of keys that
// have stopped arriving, so Close is not optional: a limiter that is never
// closed keeps that goroutine, and itself, alive for the life of the process.
// See the package documentation for what is retained and for how long.
func NewInMemoryRateLimiter(requestsPerSec float64, burstSize int, opts ...Option) (*InMemoryRateLimiter, error) {
	o := newOptions(opts)

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	allowedCounter, err := mp.NewInt64Counter(inMemoryName + "_allowed")
	if err != nil {
		return nil, errors.Wrap(err, "creating allowed counter")
	}

	rejectedCounter, err := mp.NewInt64Counter(inMemoryName + "_rejected")
	if err != nil {
		return nil, errors.Wrap(err, "creating rejected counter")
	}

	// Two eviction counters rather than one, because they mean opposite things.
	// An idle eviction reclaims a bucket that had refilled anyway and changes no
	// decision; a capacity eviction forgives a bucket that had not, so a
	// non-zero rate on it says the bound is being hit and some keys are getting
	// their allowance back early.
	idleEvictedCounter, err := mp.NewInt64Counter(inMemoryName + "_limiters_evicted_idle")
	if err != nil {
		return nil, errors.Wrap(err, "creating idle eviction counter")
	}

	capacityEvictedCounter, err := mp.NewInt64Counter(inMemoryName + "_limiters_evicted_capacity")
	if err != nil {
		return nil, errors.Wrap(err, "creating capacity eviction counter")
	}

	limitersGauge, err := mp.NewInt64Gauge(inMemoryName + "_limiters")
	if err != nil {
		return nil, errors.Wrap(err, "creating tracked limiters gauge")
	}

	window := limiterWindow(requestsPerSec, burstSize)

	r := &InMemoryRateLimiter{
		o11y:                   observability.NewObserver(inMemoryName, o.logger, o.tracerProvider),
		clock:                  o.clock,
		requestsPerSec:         requestsPerSec,
		burstSize:              burstSize,
		maxLimiters:            o.maxLimiters,
		idleTTL:                limiterIdleTTL(requestsPerSec, window),
		sweepInterval:          max(window, minSweepInterval),
		allowedCounter:         allowedCounter,
		rejectedCounter:        rejectedCounter,
		idleEvictedCounter:     idleEvictedCounter,
		capacityEvictedCounter: capacityEvictedCounter,
		limitersGauge:          limitersGauge,
		stop:                   make(chan struct{}),
		done:                   make(chan struct{}),
	}

	// Started last, so the sweep cannot observe a half-built limiter. Its
	// lifetime is the limiter's rather than any caller context's: eviction is
	// not something a caller opts into, and Close is already the lifecycle hook
	// the interface gives them.
	go r.sweepEvery()

	return r, nil
}

// Allow spends from key's token bucket. See RateLimiter.
func (r *InMemoryRateLimiter) Allow(ctx context.Context, key string, opts ...AllowOption) (Decision, error) {
	ctx, op := r.o11y.Begin(ctx)
	defer op.End()

	resolved, err := NewAllowOptions(opts...)
	if err != nil {
		return Decision{}, err
	}

	decision := r.getOrCreateLimiter(ctx, key).spend(r.clock, resolved.Cost)
	if decision.Allowed {
		r.allowedCounter.Add(ctx, 1)
	} else {
		r.rejectedCounter.Add(ctx, 1)
	}

	return decision, nil
}

// lookup returns key's entry without stamping it.
func (r *InMemoryRateLimiter) lookup(key string) (*limiterEntry, bool) {
	value, ok := r.limiters.Load(key)
	if !ok {
		return nil, false
	}

	entry, ok := value.(*limiterEntry)

	return entry, ok
}

func (r *InMemoryRateLimiter) getOrCreateLimiter(ctx context.Context, key string) *limiterEntry {
	now := r.clock.Now()

	if entry, ok := r.lookup(key); ok {
		entry.touch(now)

		return entry
	}

	fresh := newLimiterEntry(rate.NewLimiter(rate.Limit(r.requestsPerSec), r.burstSize), now)

	if value, loaded := r.limiters.LoadOrStore(key, fresh); loaded {
		if entry, ok := value.(*limiterEntry); ok {
			entry.touch(now)

			return entry
		}

		return fresh
	}

	// This call is the one that added the key, so it is the one that counts it
	// and the one that has to answer for the bound.
	r.tracked.Add(1)
	r.evictOverflow(ctx)

	return fresh
}

// Close stops the sweeper and drops every per-key limiter.
//
// It is safe to call more than once, and it waits for the sweeper to exit, so a
// caller that closes a limiter holds no goroutine of ours afterwards.
func (r *InMemoryRateLimiter) Close() error {
	r.stopOnce.Do(func() { close(r.stop) })
	<-r.done

	// Drop every per-key limiter so the map doesn't retain memory past shutdown.
	r.limiters.Clear()
	r.tracked.Store(0)

	return nil
}

// Shutdown is Close under the name a do container calls.
func (r *InMemoryRateLimiter) Shutdown(context.Context) error {
	return r.Close()
}
