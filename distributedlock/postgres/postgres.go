package postgres

import (
	"context"
	"database/sql"
	"encoding/binary"
	stderrors "errors"
	"fmt"
	"hash/fnv"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/panicking"
)

const serviceName = "postgres_distributed_lock"

var (
	_ distributedlock.Locker = (*Locker)(nil)
	_ distributedlock.Lock   = (*lock)(nil)
)

// errUnlockNotHeld is pg_advisory_unlock answering that this session did not hold
// the lock it was asked to release.
var errUnlockNotHeld = platformerrors.New("pg_advisory_unlock reported the lock was not held by this session")

// isUnlockNotHeld accepts, for circuitbreaking.Report, the unlock failure that
// proves postgres answered.
func isUnlockNotHeld(err error) bool {
	return stderrors.Is(err, errUnlockNotHeld)
}

// Locker implements distributedlock.Locker with session-scoped advisory locks, all
// of them held on one connection.
type Locker struct {
	o11y           observability.Observer
	circuitBreaker circuitbreaking.CircuitBreaker
	acquireCounter metrics.Int64Counter
	releaseCounter metrics.Int64Counter
	refreshCounter metrics.Int64Counter
	contendCounter metrics.Int64Counter
	errCounter     metrics.Int64Counter
	latencyHist    metrics.Float64Histogram
	readDB         *sql.DB
	writeDB        *sql.DB
	// turn is the right to use the session, held by whoever has sent to it. Only
	// that holder writes session or outstanding, and it does so under mu as well,
	// so it may read them without.
	turn chan struct{}
	// session is nil while no lock is held.
	session *session
	// outstanding is keyed by lock ID rather than by key, because the ID is what
	// postgres would grant the session a second time.
	outstanding     map[int64]*lock
	closing         teardown.Once
	connWaitTimeout time.Duration
	mu              sync.Mutex
	namespace       int32
}

// NewPostgresLocker constructs a new postgres-backed distributedlock.Locker.
func NewPostgresLocker(
	cfg *Config,
	db database.Client,
	cb circuitbreaking.CircuitBreaker,
	opts ...Option,
) (*Locker, error) {
	if cfg == nil {
		return nil, distributedlock.ErrNilConfig
	}
	if db == nil {
		return nil, distributedlock.ErrNilDatabaseClient
	}
	// Advisory locks pin a specific session, which needs the concrete *sql.DB (Conn) —
	// available only through the RawAccess capability, not the safe Client surface.
	raw, ok := db.(database.RawAccess)
	if !ok {
		return nil, platformerrors.New("database client does not expose raw access required for advisory locks")
	}

	resolved := cfg.WithDefaults()

	o := newOptions(opts)

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	acquireCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_acquires", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating acquire counter")
	}
	releaseCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_releases", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating release counter")
	}
	refreshCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_refreshes", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating refresh counter")
	}
	contendCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_contended", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating contention counter")
	}
	errCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_errors", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating error counter")
	}
	latencyHist, err := mp.NewFloat64Histogram(fmt.Sprintf("%s_latency_ms", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating latency histogram")
	}

	return &Locker{
		o11y:            observability.NewObserver(serviceName, o.logger, o.tracerProvider),
		readDB:          raw.ReadDB(),
		writeDB:         raw.WriteDB(),
		circuitBreaker:  circuitbreakingcfg.EnsureCircuitBreaker(cb, circuitbreakingcfg.WithLogger(o.logger)),
		acquireCounter:  acquireCounter,
		releaseCounter:  releaseCounter,
		refreshCounter:  refreshCounter,
		contendCounter:  contendCounter,
		errCounter:      errCounter,
		latencyHist:     latencyHist,
		namespace:       resolved.Namespace,
		turn:            make(chan struct{}, 1),
		outstanding:     make(map[int64]*lock),
		connWaitTimeout: resolved.ConnWaitTimeout.Duration(),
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
	if l.circuitBreaker.CannotProceed() {
		return nil, circuitbreaking.ErrCircuitBroken
	}

	defer op.Time(ctx, nil, l.latencyHist)()

	fail := func(err error) error {
		if stderrors.Is(err, distributedlock.ErrLockNotAcquired) {
			l.contendCounter.Add(ctx, 1)
			l.circuitBreaker.Succeeded()
			return distributedlock.ErrLockNotAcquired
		}
		l.errCounter.Add(ctx, 1)
		circuitbreaking.Report(l.circuitBreaker, err)
		return op.Error(err, "acquiring postgres advisory lock")
	}

	lockID := hashLockID(l.namespace, key)
	op.Set(keys.LockIDKey, lockID)

	// Whoever has the turn may be waiting on a saturated pool, so the wait for it and
	// the wait for a connection share one bound.
	waitCtx, cancel := l.withConnWait(ctx, 0)
	defer cancel()

	start := time.Now()
	if err := l.enter(waitCtx); err != nil {
		return nil, fail(l.connWaitErr(ctx, err))
	}
	defer l.leave(ctx)

	fence, err := l.tryLock(ctx, time.Since(start), lockID)
	if err != nil {
		return nil, fail(err)
	}

	h := &lock{
		locker:    l,
		key:       key,
		fence:     fence,
		lockID:    lockID,
		ttl:       ttl,
		expiresAt: time.Now().Add(ttl),
	}

	l.mu.Lock()
	l.outstanding[lockID] = h
	l.mu.Unlock()

	l.acquireCounter.Add(ctx, 1)
	l.circuitBreaker.Succeeded()
	return h, nil
}

// Ping implements distributedlock.Locker by pinging the underlying read DB.
func (l *Locker) Ping(ctx context.Context) error {
	return l.readDB.PingContext(ctx)
}

// Close releases all outstanding locks held by this Locker. After Close, individual
// Lock handles will see ErrLockNotHeld on Release/Refresh.
func (l *Locker) Close() error {
	l.mu.Lock()
	idle := l.session == nil
	l.mu.Unlock()

	// An Acquire waiting for a connection has the turn, and nothing to release.
	if idle {
		return nil
	}

	ctx := context.Background()
	if err := l.enter(ctx); err != nil {
		return err
	}
	defer l.leave(ctx)

	for _, h := range l.outstanding {
		if lost, err := l.unlock(ctx, h); err != nil {
			// Everything on this connection is being released, so ending its session
			// does the rest.
			if !lost {
				l.dropSession(err)
			}
			return err
		}
	}

	return nil
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done.
func (l *Locker) Shutdown(ctx context.Context) error {
	return l.closing.Do(ctx, l.Close)
}

// release runs the unlock SQL on the session and removes the handle from the
// Locker's outstanding map.
//
// It reports its outcome to the circuit breaker but never asks it for permission,
// and it does not give up when ctx is done. An advisory lock has no server-side
// expiry, so a release that was refused or abandoned would leave the lock held
// until Close.
func (l *Locker) release(ctx context.Context, h *lock) error {
	ctx, op := l.o11y.Begin(ctx,
		observability.WithValue(keys.LockKeyKey, h.key),
		observability.WithValue(keys.LockIDKey, h.lockID),
	)
	defer op.End()

	defer op.Time(ctx, nil, l.latencyHist)()

	if !l.holds(h) {
		return distributedlock.ErrLockNotHeld
	}

	if err := l.enter(context.WithoutCancel(ctx)); err != nil {
		return op.Error(err, "waiting for the postgres lock session")
	}
	defer l.leave(ctx)

	// The session may have been lost while this waited.
	if !l.holds(h) {
		return distributedlock.ErrLockNotHeld
	}

	// If the TTL has already elapsed the caller no longer owns the lock, but the
	// underlying advisory lock is still held: free it, then report the lock as no
	// longer held per the Lock contract.
	expired := h.expired()

	lost, err := l.unlock(ctx, h)
	circuitbreaking.Report(l.circuitBreaker, err, isUnlockNotHeld)
	if err != nil {
		l.errCounter.Add(ctx, 1)
		if lost {
			op.Acknowledge(err, "releasing postgres advisory lock on a lost session")
			return distributedlock.ErrLockNotHeld
		}
		return op.Error(err, "releasing postgres advisory lock")
	}

	if expired {
		return distributedlock.ErrLockNotHeld
	}

	l.releaseCounter.Add(ctx, 1)
	return nil
}

// refresh validates that the session is still alive. Postgres advisory
// locks have no native TTL; refreshing is purely a liveness check that lets the
// caller bump their local TTL bookkeeping.
func (l *Locker) refresh(ctx context.Context, h *lock, ttl time.Duration) error {
	ctx, op := l.o11y.Begin(ctx,
		observability.WithValue(keys.LockKeyKey, h.key),
		observability.WithValue(keys.LockIDKey, h.lockID),
		observability.WithValue(keys.LockTTLKey, ttl),
	)
	defer op.End()

	if ttl <= 0 {
		return distributedlock.ErrInvalidTTL
	}
	if l.circuitBreaker.CannotProceed() {
		return circuitbreaking.ErrCircuitBroken
	}

	defer op.Time(ctx, nil, l.latencyHist)()

	if !l.holds(h) {
		// Hands the call back: postgres was never asked.
		l.circuitBreaker.Succeeded()
		return distributedlock.ErrLockNotHeld
	}

	// A caller that gives up waiting has not lost its lock, so this is not
	// ErrLockNotHeld.
	if err := l.enter(ctx); err != nil {
		l.errCounter.Add(ctx, 1)
		circuitbreaking.Report(l.circuitBreaker, err)
		return op.Error(err, "waiting for the postgres lock session")
	}

	// The session may have been lost while this waited.
	if !l.holds(h) {
		l.leave(ctx)
		l.circuitBreaker.Succeeded()
		return distributedlock.ErrLockNotHeld
	}

	// A lock whose TTL has elapsed can no longer be refreshed. Free the advisory
	// lock, then report it as no longer held so the caller reacquires rather than
	// assuming continued ownership.
	if h.expired() {
		_, err := l.unlock(ctx, h)
		l.leave(ctx)
		circuitbreaking.Report(l.circuitBreaker, err, isUnlockNotHeld)
		if err != nil {
			op.Acknowledge(err, "releasing expired postgres advisory lock during refresh")
		}
		return distributedlock.ErrLockNotHeld
	}

	// The check runs to its own deadline, because interrupting it would close the
	// connection. A caller whose context ends first is let go, and the check keeps the
	// turn until it finishes.
	checked := make(chan error, 1)
	go func() {
		checked <- panicking.Contain(func() error {
			defer l.leave(ctx)
			return l.checkAlive(ctx)
		})
	}()

	select {
	case err := <-checked:
		if err != nil {
			l.errCounter.Add(ctx, 1)
			circuitbreaking.Report(l.circuitBreaker, err)
			return distributedlock.ErrLockNotHeld
		}
	case <-ctx.Done():
		l.errCounter.Add(ctx, 1)
		circuitbreaking.Report(l.circuitBreaker, ctx.Err())
		return op.Error(ctx.Err(), "checking the postgres lock session")
	}

	l.refreshCounter.Add(ctx, 1)
	l.circuitBreaker.Succeeded()
	return nil
}

// lock is the postgres-backed Lock handle. The lock itself is on its Locker's
// session, which every other handle from that Locker shares.
type lock struct {
	locker    *Locker
	expiresAt time.Time
	key       string
	fence     uint64
	lockID    int64
	ttl       time.Duration
}

// expired reports whether the lock's TTL has elapsed. Postgres advisory locks have
// no server-side expiry, so we track it client-side to honor the Lock contract's
// TTL semantics (mirroring the redis/memory backends): once expired, the handle is
// treated as no longer held.
func (l *lock) expired() bool {
	return time.Now().After(l.expiresAt)
}

// Key implements distributedlock.Lock.
func (l *lock) Key() string { return l.key }

// TTL implements distributedlock.Lock.
func (l *lock) TTL() time.Duration { return l.ttl }

// Token implements distributedlock.Lock.
func (l *lock) Token() uint64 { return l.fence }

// Release implements distributedlock.Lock.
func (l *lock) Release(ctx context.Context) error {
	return l.locker.release(ctx, l)
}

// Refresh implements distributedlock.Lock.
func (l *lock) Refresh(ctx context.Context, ttl time.Duration) error {
	if err := l.locker.refresh(ctx, l, ttl); err != nil {
		return err
	}
	l.ttl = ttl
	l.expiresAt = time.Now().Add(ttl)
	return nil
}

// hashLockID derives a stable int64 lock id from a (namespace, key) pair using
// FNV-64a. The namespace prefix lets independent services share a Postgres cluster
// without colliding on the advisory-lock id space.
func hashLockID(namespace int32, key string) int64 {
	h := fnv.New64a()
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(namespace))
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte(key))
	return int64(h.Sum64())
}
