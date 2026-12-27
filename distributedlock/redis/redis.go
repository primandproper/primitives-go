package redis

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/primandproper/primitives-go/v3/cache/redis/slots"
	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/internal/redisclient"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	"github.com/redis/go-redis/v9"
)

const serviceName = "redis_distributed_lock"

// redisKeyKey names the prefixed key this provider actually writes, which is not
// the same datum as the lock's name and so does not belong under
// keys.LockKeyKey. The lock's name is what correlates a trace across providers;
// this is what an operator types into redis-cli.
const redisKeyKey = "lock.redis_key"

// fenceSuffix is appended to a lock's key to name its fencing-token counter.
const fenceSuffix = ":fence"

// acquireScript atomically takes the lock key and draws its fencing token.
// Returns the token, or 0 if the lock is already held.
//
// The counter moves before the lock is written because Redis does not roll a
// script back: were INCR to fail after the SET, the key would stay locked with
// nobody holding it.
const acquireScript = `
if redis.call("EXISTS", KEYS[1]) == 1 then
    return 0
end
local fence = redis.call("INCR", KEYS[2])
redis.call("SET", KEYS[1], ARGV[1], "PX", ARGV[2])
return fence
`

// acquireUnfencedScript atomically takes the lock key and touches nothing else.
// Returns 1, or 0 if the lock is already held.
const acquireUnfencedScript = `
if redis.call("SET", KEYS[1], ARGV[1], "NX", "PX", ARGV[2]) then
    return 1
end
return 0
`

// releaseScript atomically deletes the lock key only if its current value matches
// the supplied ownership token. Returns 1 on successful release, 0 if the caller
// no longer owns the lock (expired, stolen, already released).
const releaseScript = `
if redis.call("GET", KEYS[1]) == ARGV[1] then
    return redis.call("DEL", KEYS[1])
else
    return 0
end
`

// refreshScript atomically extends the lock's TTL only if its current value matches
// the supplied ownership token. Returns 1 on successful refresh, 0 if the caller
// no longer owns the lock.
const refreshScript = `
if redis.call("GET", KEYS[1]) == ARGV[1] then
    return redis.call("PEXPIRE", KEYS[1], ARGV[2])
else
    return 0
end
`

// redisClient is the subset of go-redis we depend on. Defining it as an interface
// keeps the Locker testable without requiring a real Redis for unit tests.
type redisClient interface {
	Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd
	Ping(ctx context.Context) *redis.StatusCmd
	Close() error
}

var (
	_ distributedlock.Locker         = (*Locker)(nil)
	_ distributedlock.UnfencedLocker = (*Locker)(nil)
	_ distributedlock.Lock           = (*lock)(nil)
)

type Locker struct {
	o11y           observability.Observer
	client         redisClient
	circuitBreaker circuitbreaking.CircuitBreaker
	acquireCounter metrics.Int64Counter
	releaseCounter metrics.Int64Counter
	refreshCounter metrics.Int64Counter
	contendCounter metrics.Int64Counter
	errCounter     metrics.Int64Counter
	latencyHist    metrics.Float64Histogram
	keyPrefix      string
	closing        teardown.Once
	isCluster      bool
}

// NewRedisLocker constructs a new Redis-backed distributedlock.Locker.
func NewRedisLocker(
	cfg *Config,
	cb circuitbreaking.CircuitBreaker,
	opts ...Option,
) (*Locker, error) {
	if cfg == nil {
		return nil, distributedlock.ErrNilConfig
	}

	resolved := cfg.WithDefaults()

	client, err := buildRedisClient(&resolved)
	if err != nil {
		return nil, platformerrors.Wrap(err, "building redis client")
	}

	_, isCluster := client.(*redis.ClusterClient)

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
		o11y:           observability.NewObserver(serviceName, o.logger, o.tracerProvider),
		client:         client,
		circuitBreaker: circuitbreakingcfg.EnsureCircuitBreaker(cb, circuitbreakingcfg.WithLogger(o.logger)),
		acquireCounter: acquireCounter,
		releaseCounter: releaseCounter,
		refreshCounter: refreshCounter,
		contendCounter: contendCounter,
		errCounter:     errCounter,
		latencyHist:    latencyHist,
		keyPrefix:      resolved.KeyPrefix,
		isCluster:      isCluster,
	}, nil
}

// Acquire implements distributedlock.Locker.
func (l *Locker) Acquire(ctx context.Context, key string, ttl time.Duration) (distributedlock.Lock, error) {
	return l.acquire(ctx, key, ttl, true)
}

// AcquireUnfenced implements distributedlock.UnfencedLocker. Unlike Acquire it
// leaves nothing in Redis once the lock is released or expires.
func (l *Locker) AcquireUnfenced(ctx context.Context, key string, ttl time.Duration) (distributedlock.Lock, error) {
	return l.acquire(ctx, key, ttl, false)
}

// acquire takes the lock, drawing a fencing token for it if fenced.
func (l *Locker) acquire(ctx context.Context, key string, ttl time.Duration, fenced bool) (distributedlock.Lock, error) {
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

	token := identifiers.New()
	fullKey := l.keyPrefix + key
	// PX counts whole milliseconds and refuses zero.
	ttlMillis := max(ttl.Milliseconds(), 1)

	script, scriptKeys := acquireUnfencedScript, []string{fullKey}
	if fenced {
		script, scriptKeys = acquireScript, []string{fullKey, fenceKey(fullKey, l.isCluster)}
	}

	// Either script answers 0 when the lock is already held.
	fence, err := l.client.Eval(ctx, script, scriptKeys, token, ttlMillis).Uint64()
	if err != nil {
		l.errCounter.Add(ctx, 1)
		circuitbreaking.Report(l.circuitBreaker, err)
		return nil, op.Error(err, "acquiring lock %q", key)
	}
	if fence == 0 {
		// Backend healthy, contention is the expected outcome — don't fail the breaker.
		l.contendCounter.Add(ctx, 1)
		l.circuitBreaker.Succeeded()
		return nil, distributedlock.ErrLockNotAcquired
	}

	if !fenced {
		// The script's 1 says the lock was taken. It is not a token.
		fence = 0
	}

	l.acquireCounter.Add(ctx, 1)
	l.circuitBreaker.Succeeded()

	return &lock{
		locker:  l,
		key:     key,
		fullKey: fullKey,
		token:   token,
		fence:   fence,
		ttl:     ttl,
	}, nil
}

// Ping implements distributedlock.Locker.
func (l *Locker) Ping(ctx context.Context) error {
	return l.client.Ping(ctx).Err()
}

// Close implements distributedlock.Locker.
func (l *Locker) Close() error {
	return l.Shutdown(context.Background())
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done. The two share one release: whichever is called
// first performs it, and both report how it went.
func (l *Locker) Shutdown(ctx context.Context) error {
	return l.closing.Do(ctx, l.client.Close)
}

// release runs the compare-and-delete release script and translates the result.
//
// It reports its outcome to the circuit breaker but never asks it for permission:
// a release refused by an open breaker would hold the key until its TTL lapsed,
// against a Redis that may well be answering again.
func (l *Locker) release(ctx context.Context, key, fullKey, token string) error {
	ctx, op := l.o11y.Begin(ctx,
		observability.WithValue(keys.LockKeyKey, key),
		observability.WithValue(redisKeyKey, fullKey),
	)
	defer op.End()

	defer op.Time(ctx, nil, l.latencyHist)()

	res, err := l.client.Eval(ctx, releaseScript, []string{fullKey}, token).Int64()
	if err != nil {
		l.errCounter.Add(ctx, 1)
		circuitbreaking.Report(l.circuitBreaker, err)
		return op.Error(err, "releasing lock")
	}
	if res == 0 {
		// Redis answered: the key no longer holds this handle's token.
		l.circuitBreaker.Succeeded()
		return distributedlock.ErrLockNotHeld
	}

	l.releaseCounter.Add(ctx, 1)
	l.circuitBreaker.Succeeded()
	return nil
}

// refresh runs the compare-and-pexpire refresh script and translates the result.
func (l *Locker) refresh(ctx context.Context, key, fullKey, token string, ttl time.Duration) error {
	ctx, op := l.o11y.Begin(ctx,
		observability.WithValue(keys.LockKeyKey, key),
		observability.WithValue(redisKeyKey, fullKey),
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

	// PEXPIRE counts whole milliseconds, and zero deletes the key.
	ttlMillis := max(ttl.Milliseconds(), 1)
	res, err := l.client.Eval(ctx, refreshScript, []string{fullKey}, token, ttlMillis).Int64()
	if err != nil {
		l.errCounter.Add(ctx, 1)
		circuitbreaking.Report(l.circuitBreaker, err)
		return op.Error(err, "refreshing lock")
	}
	if res == 0 {
		// Redis answered: the key no longer holds this handle's token.
		l.circuitBreaker.Succeeded()
		return distributedlock.ErrLockNotHeld
	}

	l.refreshCounter.Add(ctx, 1)
	l.circuitBreaker.Succeeded()
	return nil
}

// lock is the redis-backed Lock handle.
type lock struct {
	locker  *Locker
	key     string
	fullKey string
	token   string
	fence   uint64
	ttl     time.Duration
}

// Key implements distributedlock.Lock.
func (l *lock) Key() string { return l.key }

// TTL implements distributedlock.Lock.
func (l *lock) TTL() time.Duration { return l.ttl }

// Token implements distributedlock.Lock.
func (l *lock) Token() uint64 { return l.fence }

// Release implements distributedlock.Lock.
func (l *lock) Release(ctx context.Context) error {
	return l.locker.release(ctx, l.key, l.fullKey, l.token)
}

// Refresh implements distributedlock.Lock.
func (l *lock) Refresh(ctx context.Context, ttl time.Duration) error {
	if err := l.locker.refresh(ctx, l.key, l.fullKey, l.token, ttl); err != nil {
		return err
	}
	l.ttl = ttl
	return nil
}

// fenceKey names the counter fullKey's fencing tokens are drawn from.
//
// It is fullKey plus fenceSuffix, except on a cluster where that name hashes to
// a different slot from fullKey: a script may only touch keys in one slot, so
// there the name carries a hash tag that puts it beside the lock.
func fenceKey(fullKey string, isCluster bool) string {
	name := fullKey + fenceSuffix
	if !isCluster {
		return name
	}

	slot := slots.SlotForKey(fullKey)
	if slots.SlotForKey(name) == slot {
		return name
	}

	if tagged := "{" + fullKey + "}" + fenceSuffix; slots.SlotForKey(tagged) == slot {
		return tagged
	}

	// A key containing "}" cannot be its own hash tag, so find a number that
	// hashes to its slot instead. There are 16384 slots, so this ends quickly.
	for n := 0; ; n++ {
		if tag := strconv.Itoa(n); slots.Slot(tag) == slot {
			return "{" + tag + "}" + name
		}
	}
}

// buildRedisClient opens the connection this locker acquires and refreshes
// through.
func buildRedisClient(cfg *Config) (redisClient, error) {
	return redisclient.New(redisclient.Config{
		Username:  cfg.Username,
		Password:  cfg.Password.Reveal(),
		Addresses: cfg.Addresses,
		Cluster:   cfg.Cluster,
		TLS:       cfg.TLS,
		DB:        cfg.DB,
	})
}
