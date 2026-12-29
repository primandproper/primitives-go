package memory

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
)

const serviceName = "in_memory_distributed_lock"

// lockHeldKey is set to false on the span of a release that found the lock
// already gone.
const lockHeldKey = "lock.held"

var (
	_ distributedlock.Locker = (*Locker)(nil)
	_ distributedlock.Lock   = (*lock)(nil)
)

// held tracks the current owner of a key.
type held struct {
	expires time.Time
	token   string
}

// expired reports whether the TTL has run out at now. The deadline itself is
// already expired. Acquire, Release and Refresh all ask here, so that no instant
// exists at which a key is free to take and its old holder can still extend it.
func (h *held) expired(now time.Time) bool {
	return !now.Before(h.expires)
}

// Locker is a single-process distributedlock.Locker. It uses a sync.Mutex over an
// in-memory map and lazy expiration on each Acquire — there is no background
// goroutine. It is intended for tests, single-replica deployments, and as a clear
// reference implementation of the lock semantics.
type Locker struct {
	o11y           observability.Observer
	clock          clock.Clock
	held           map[string]*held
	acquireCounter metrics.Int64Counter
	releaseCounter metrics.Int64Counter
	refreshCounter metrics.Int64Counter
	contendCounter metrics.Int64Counter
	latencyHist    metrics.Float64Histogram
	// fence is the last fencing token handed out. One counter serves every key,
	// which keeps each key's tokens increasing without an entry per key that
	// could never be swept.
	fence uint64
	mu    sync.Mutex
}

// NewLocker constructs a new in-memory Locker.
func NewLocker(opts ...Option) (*Locker, error) {
	o := newOptions(opts)

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	acquireCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_acquires", serviceName))
	if err != nil {
		return nil, errors.Wrap(err, "creating acquire counter")
	}
	releaseCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_releases", serviceName))
	if err != nil {
		return nil, errors.Wrap(err, "creating release counter")
	}
	refreshCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_refreshes", serviceName))
	if err != nil {
		return nil, errors.Wrap(err, "creating refresh counter")
	}
	contendCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_contended", serviceName))
	if err != nil {
		return nil, errors.Wrap(err, "creating contention counter")
	}
	latencyHist, err := mp.NewFloat64Histogram(fmt.Sprintf("%s_latency_ms", serviceName))
	if err != nil {
		return nil, errors.Wrap(err, "creating latency histogram")
	}

	lockClock := o.clock
	if lockClock == nil {
		lockClock = clock.NewClock()
	}

	return &Locker{
		o11y:           observability.NewObserver(serviceName, o.logger, o.tracerProvider),
		clock:          lockClock,
		held:           make(map[string]*held),
		acquireCounter: acquireCounter,
		releaseCounter: releaseCounter,
		refreshCounter: refreshCounter,
		contendCounter: contendCounter,
		latencyHist:    latencyHist,
	}, nil
}

// Acquire implements distributedlock.Locker.
func (l *Locker) Acquire(ctx context.Context, key string, ttl time.Duration) (distributedlock.Lock, error) {
	ctx, op := l.o11y.Begin(ctx,
		observability.WithValue(keys.LockKeyKey, key),
		observability.WithValue(keys.LockTTLKey, ttl),
	)
	defer op.End()

	if key == "" {
		return nil, distributedlock.ErrEmptyKey
	}
	if ttl <= 0 {
		return nil, distributedlock.ErrInvalidTTL
	}

	startTime := l.clock.Now()
	defer func() {
		l.latencyHist.Record(ctx, float64(l.clock.Since(startTime).Milliseconds()))
	}()

	l.mu.Lock()
	defer l.mu.Unlock()

	// Opportunistically sweep entries whose TTL has elapsed. Per-key expiry below
	// only reclaims a key that is acquired again; without this sweep, keys acquired
	// once and never re-acquired would accumulate for the life of the process. n is
	// the number of live locks, which for this single-process backend is small.
	now := l.clock.Now()
	for k, h := range l.held {
		if h.expired(now) {
			delete(l.held, k)
		}
	}

	if existing, ok := l.held[key]; ok && !existing.expired(now) {
		l.contendCounter.Add(ctx, 1)
		return nil, distributedlock.ErrLockNotAcquired
	}

	token := identifiers.New()
	l.held[key] = &held{token: token, expires: now.Add(ttl)}
	l.fence++
	l.acquireCounter.Add(ctx, 1)

	return &lock{
		locker: l,
		key:    key,
		token:  token,
		fence:  l.fence,
		ttl:    ttl,
	}, nil
}

// Ping implements distributedlock.Locker.
func (*Locker) Ping(_ context.Context) error {
	return nil
}

// Close drops all currently held locks. After Close, outstanding handles will see
// ErrLockNotHeld on Release/Refresh.
func (l *Locker) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held = make(map[string]*held)
	return nil
}

// Shutdown is Close under the name a do container calls.
func (l *Locker) Shutdown(context.Context) error {
	return l.Close()
}

// release is the internal release path called by lock handles. It runs under the
// Locker's mutex and verifies the token still owns the key.
//
// It spans and times like Acquire does. A lock that is no longer held is returned
// to the caller and not logged, as in the redis and postgres providers: only the
// caller knows whether it matters, and one that keeps a lock until it lapses
// expects it. The span records it either way.
func (l *Locker) release(ctx context.Context, key, token string) error {
	ctx, op := l.o11y.BeginCustom(ctx, "release")
	defer op.End()

	op.Set(keys.LockKeyKey, key)

	startTime := l.clock.Now()
	defer func() {
		l.latencyHist.Record(ctx, float64(l.clock.Since(startTime).Milliseconds()))
	}()

	l.mu.Lock()
	defer l.mu.Unlock()

	current, ok := l.held[key]
	if !ok || current.token != token || current.expired(l.clock.Now()) {
		op.SpanOnly(lockHeldKey, false)

		return distributedlock.ErrLockNotHeld
	}
	delete(l.held, key)
	l.releaseCounter.Add(ctx, 1)
	return nil
}

// refresh is the internal refresh path called by lock handles. It runs under the
// Locker's mutex and verifies the token still owns the key before extending TTL.
func (l *Locker) refresh(ctx context.Context, key, token string, ttl time.Duration) error {
	ctx, op := l.o11y.BeginCustom(ctx, "refresh")
	defer op.End()

	op.Set(keys.LockKeyKey, key).Set(keys.LockTTLKey, ttl)

	if ttl <= 0 {
		return op.Error(distributedlock.ErrInvalidTTL, "refreshing lock")
	}

	startTime := l.clock.Now()
	defer func() {
		l.latencyHist.Record(ctx, float64(l.clock.Since(startTime).Milliseconds()))
	}()

	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.clock.Now()

	current, ok := l.held[key]
	if !ok || current.token != token || current.expired(now) {
		return op.Error(distributedlock.ErrLockNotHeld, "refreshing lock")
	}
	current.expires = now.Add(ttl)
	l.refreshCounter.Add(ctx, 1)
	return nil
}

// lock is the in-memory Lock handle.
type lock struct {
	locker *Locker
	key    string
	token  string
	fence  uint64
	ttl    time.Duration
}

// Key implements distributedlock.Lock.
func (l *lock) Key() string { return l.key }

// TTL implements distributedlock.Lock.
func (l *lock) TTL() time.Duration { return l.ttl }

// Token implements distributedlock.Lock.
func (l *lock) Token() uint64 { return l.fence }

// Release implements distributedlock.Lock.
func (l *lock) Release(ctx context.Context) error {
	return l.locker.release(ctx, l.key, l.token)
}

// Refresh implements distributedlock.Lock.
func (l *lock) Refresh(ctx context.Context, ttl time.Duration) error {
	if err := l.locker.refresh(ctx, l.key, l.token, ttl); err != nil {
		return err
	}
	l.ttl = ttl
	return nil
}
