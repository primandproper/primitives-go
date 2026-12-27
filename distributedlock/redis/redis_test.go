package redis

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/cache/redis/slots"
	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	"github.com/primandproper/primitives-go/v3/distributedlock/distributedlocktest"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/observability"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"
	"github.com/primandproper/primitives-go/v3/testutils/containers/redistest"

	"github.com/redis/go-redis/v9"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/shoenig/test/wait"
	"go.opentelemetry.io/otel/metric"
)

func buildContainerBackedRedisConfig(t *testing.T) *Config {
	t.Helper()

	container := redistest.Start(t)
	return &Config{
		Addresses: []string{redistest.Address(t, container)},
		KeyPrefix: "lock:",
	}
}

func newTestLocker(t *testing.T, cfg *Config) distributedlock.Locker {
	t.Helper()
	l, err := NewRedisLocker(cfg, cbnoop.NewCircuitBreaker())
	must.NoError(t, err)
	must.NotNil(t, l)
	return l
}

// directRedisClient builds a raw go-redis client against the same address. Tests
// use it to forge ownership tokens and verify the wrong-owner branch.
func directRedisClient(t *testing.T, cfg *Config) *redis.Client {
	t.Helper()
	return redis.NewClient(&redis.Options{
		Addr:     cfg.Addresses[0],
		Username: cfg.Username,
		Password: cfg.Password.Reveal(),
	})
}

// --------- unit tests (no container) ---------

// fakeRedisClient is a hand-written stand-in for the redisClient interface so
// the Locker logic can be exercised without a real Redis. Each command kind has
// a configurable result + error, and call counts are recorded for assertions.
type fakeRedisClient struct {
	acquireErr  error
	evalErr     error
	pingErr     error
	closeErr    error
	lastEvalKey string
	lastEvalArg []any
	acquireKeys []string
	acquireArgs []any
	closeCalls  int
	pingCalls   int
	evalCalls   int
	evalResult  int64
	fence       int64
}

func (f *fakeRedisClient) Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
	if script == acquireScript || script == acquireUnfencedScript {
		f.acquireKeys = keys
		f.acquireArgs = args
		cmd := redis.NewCmd(ctx)
		cmd.SetVal(f.fence)
		if f.acquireErr != nil {
			cmd.SetErr(f.acquireErr)
		}
		return cmd
	}

	f.evalCalls++
	if len(keys) > 0 {
		f.lastEvalKey = keys[0]
	}
	f.lastEvalArg = args
	cmd := redis.NewCmd(ctx)
	cmd.SetVal(f.evalResult)
	if f.evalErr != nil {
		cmd.SetErr(f.evalErr)
	}
	return cmd
}

func (f *fakeRedisClient) Ping(ctx context.Context) *redis.StatusCmd {
	f.pingCalls++
	cmd := redis.NewStatusCmd(ctx)
	cmd.SetVal("PONG")
	if f.pingErr != nil {
		cmd.SetErr(f.pingErr)
	}
	return cmd
}

func (f *fakeRedisClient) Close() error {
	f.closeCalls++
	return f.closeErr
}

// errorAtCallProvider wraps a noop metrics provider but injects errors at a
// specific Int64Counter call index or on the Float64Histogram call. It exists
// so the constructor's metric-creation error branches can be exercised.
type errorAtCallProvider struct {
	metrics.Provider
	errOnInt64Counter     int
	int64CallCount        int
	errOnFloat64Histogram bool
}

func newErrorAtCallProvider(int64FailIdx int, histFail bool) *errorAtCallProvider {
	return &errorAtCallProvider{
		Provider:              metricsnoop.NewMetricsProvider(),
		errOnInt64Counter:     int64FailIdx,
		errOnFloat64Histogram: histFail,
	}
}

func (p *errorAtCallProvider) NewInt64Counter(name string, options ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
	p.int64CallCount++
	if p.errOnInt64Counter == p.int64CallCount {
		return nil, errors.New("simulated counter error")
	}
	return p.Provider.NewInt64Counter(name, options...)
}

func (p *errorAtCallProvider) NewFloat64Histogram(name string, options ...metric.Float64HistogramOption) (metrics.Float64Histogram, error) {
	if p.errOnFloat64Histogram {
		return nil, errors.New("simulated histogram error")
	}
	return p.Provider.NewFloat64Histogram(name, options...)
}

// newUnitLocker constructs a *Locker directly with a fake client so unit tests
// can exercise the per-method logic without going through buildRedisClient.
func newUnitLocker(t *testing.T, client redisClient, cb circuitbreaking.CircuitBreaker) *Locker {
	t.Helper()
	mp := metricsnoop.NewMetricsProvider()
	acquireCounter, err := mp.NewInt64Counter("redis_distributed_lock_acquires")
	must.NoError(t, err)
	releaseCounter, err := mp.NewInt64Counter("redis_distributed_lock_releases")
	must.NoError(t, err)
	refreshCounter, err := mp.NewInt64Counter("redis_distributed_lock_refreshes")
	must.NoError(t, err)
	contendCounter, err := mp.NewInt64Counter("redis_distributed_lock_contended")
	must.NoError(t, err)
	errCounter, err := mp.NewInt64Counter("redis_distributed_lock_errors")
	must.NoError(t, err)
	latencyHist, err := mp.NewFloat64Histogram("redis_distributed_lock_latency_ms")
	must.NoError(t, err)
	if cb == nil {
		cb = cbnoop.NewCircuitBreaker()
	}
	return &Locker{
		o11y:           observability.NewObserver("test", loggingnoop.NewLogger(), tracingnoop.NewTracerProvider()),
		client:         client,
		circuitBreaker: cb,
		acquireCounter: acquireCounter,
		releaseCounter: releaseCounter,
		refreshCounter: refreshCounter,
		contendCounter: contendCounter,
		errCounter:     errCounter,
		latencyHist:    latencyHist,
		keyPrefix:      "lock:",
	}
}

// newTrippableBreaker returns a breaker that proceeds until trip is called and
// refuses everything after.
func newTrippableBreaker() (cb *circuitbreakingmock.CircuitBreakerMock, trip func()) {
	var open atomic.Bool

	return &circuitbreakingmock.CircuitBreakerMock{
		CanProceedFunc:    func() bool { return !open.Load() },
		CannotProceedFunc: open.Load,
		SucceededFunc:     func() {},
		FailedFunc:        func() {},
	}, func() { open.Store(true) }
}

// newRecordingLocker builds a *Locker with a RecordingObserver swapped in, so a
// test can drive a method and assert that its operation ran (and recorded errors
// on failure paths).
func newRecordingLocker(t *testing.T, client redisClient, cb circuitbreaking.CircuitBreaker) (*Locker, *observability.RecordingObserver) {
	t.Helper()
	l := newUnitLocker(t, client, cb)
	obs := observability.NewRecordingObserver()
	l.o11y = obs
	return l, obs
}

func TestNewRedisLocker(T *testing.T) {
	T.Parallel()

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()
		_, err := NewRedisLocker(nil, cbnoop.NewCircuitBreaker())
		must.ErrorIs(t, err, distributedlock.ErrNilConfig)
	})

	T.Run("empty addresses", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Addresses: nil, KeyPrefix: "lock:"}
		l, err := NewRedisLocker(cfg, cbnoop.NewCircuitBreaker())
		must.Error(t, err)
		test.Nil(t, l)
	})

	T.Run("standard happy path", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Addresses: []string{"localhost:0"}, KeyPrefix: "lock:"}
		l, err := NewRedisLocker(cfg, cbnoop.NewCircuitBreaker())
		must.NoError(t, err)
		must.NotNil(t, l)
		must.NoError(t, l.Close())
	})

	T.Run("cluster mode happy path", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Addresses: []string{"localhost:0", "localhost:1"}, KeyPrefix: "lock:"}
		l, err := NewRedisLocker(cfg, cbnoop.NewCircuitBreaker())
		must.NoError(t, err)
		must.NotNil(t, l)
		must.NoError(t, l.Close())
	})

	// Each metric counter creation has its own error branch; exercise them all so
	// no error path is left untested.
	for idx := 1; idx <= 5; idx++ {
		T.Run("int64 counter creation failure", func(t *testing.T) {
			t.Parallel()
			cfg := &Config{Addresses: []string{"localhost:0"}}
			mp := newErrorAtCallProvider(idx, false)
			_, err := NewRedisLocker(cfg, cbnoop.NewCircuitBreaker(), WithMetricsProvider(mp))
			must.Error(t, err)
		})
	}

	T.Run("float64 histogram creation failure", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Addresses: []string{"localhost:0"}}
		mp := newErrorAtCallProvider(0, true)
		_, err := NewRedisLocker(cfg, cbnoop.NewCircuitBreaker(), WithMetricsProvider(mp))
		must.Error(t, err)
	})
}

func TestLocker_Acquire(T *testing.T) {
	T.Parallel()

	T.Run("happy path", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 7}
		l, obs := newRecordingLocker(t, fc, nil)

		got, err := l.Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)
		must.NotNil(t, got)
		test.EqOp(t, "k", got.Key())
		test.EqOp(t, time.Minute, got.TTL())
		test.EqOp(t, uint64(7), got.Token())
		test.Eq(t, []string{"lock:k", "lock:k:fence"}, fc.acquireKeys)
		must.SliceLen(t, 2, fc.acquireArgs)
		test.Eq(t, any(time.Minute.Milliseconds()), fc.acquireArgs[1])

		op := obs.ObservedOperationWithData(t, map[string]any{})
		must.SliceEmpty(t, op.Errors)
	})

	T.Run("rejects empty key", func(t *testing.T) {
		t.Parallel()
		l := newUnitLocker(t, &fakeRedisClient{}, nil)
		_, err := l.Acquire(t.Context(), "", time.Minute)
		must.ErrorIs(t, err, distributedlock.ErrEmptyKey)
	})

	T.Run("rejects zero TTL", func(t *testing.T) {
		t.Parallel()
		l := newUnitLocker(t, &fakeRedisClient{}, nil)
		_, err := l.Acquire(t.Context(), "k", 0)
		must.ErrorIs(t, err, distributedlock.ErrInvalidTTL)
	})

	T.Run("rejects negative TTL", func(t *testing.T) {
		t.Parallel()
		l := newUnitLocker(t, &fakeRedisClient{}, nil)
		_, err := l.Acquire(t.Context(), "k", -time.Second)
		must.ErrorIs(t, err, distributedlock.ErrInvalidTTL)
	})

	T.Run("blocked by circuit breaker", func(t *testing.T) {
		t.Parallel()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return true },
		}
		l := newUnitLocker(t, &fakeRedisClient{}, cb)

		_, err := l.Acquire(t.Context(), "k", time.Minute)
		must.ErrorIs(t, err, circuitbreaking.ErrCircuitBroken)
		must.SliceNotEmpty(t, cb.CannotProceedCalls())
	})

	T.Run("acquire backend error trips breaker", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{acquireErr: errors.New("redis down")}
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return false },
			FailedFunc:        func() {},
		}
		l, obs := newRecordingLocker(t, fc, cb)

		_, err := l.Acquire(t.Context(), "k", time.Minute)
		must.Error(t, err)
		must.SliceNotEmpty(t, cb.CannotProceedCalls())
		must.SliceNotEmpty(t, cb.FailedCalls())

		// The backend failure must be recorded on the operation.
		op := obs.ObservedOperationWithData(t, map[string]any{})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("contention does not fail breaker", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 0}
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return false },
			SucceededFunc:     func() {},
		}
		l := newUnitLocker(t, fc, cb)

		_, err := l.Acquire(t.Context(), "k", time.Minute)
		must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)
		must.SliceNotEmpty(t, cb.CannotProceedCalls())
		must.SliceNotEmpty(t, cb.SucceededCalls())
	})
}

func TestLocker_AcquireUnfenced(T *testing.T) {
	T.Parallel()

	T.Run("names no counter and has no token", func(t *testing.T) {
		t.Parallel()

		fc := &fakeRedisClient{fence: 1}
		l := newUnitLocker(t, fc, nil)

		got, err := l.AcquireUnfenced(t.Context(), "k", time.Minute)
		must.NoError(t, err)
		test.EqOp(t, "k", got.Key())
		test.EqOp(t, time.Minute, got.TTL())
		test.EqOp(t, uint64(0), got.Token())
		test.Eq(t, []string{"lock:k"}, fc.acquireKeys)
	})

	T.Run("contention", func(t *testing.T) {
		t.Parallel()

		l := newUnitLocker(t, &fakeRedisClient{}, nil)

		_, err := l.AcquireUnfenced(t.Context(), "k", time.Minute)
		must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)
	})
}

func TestFenceKey(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct{ key, single, cluster string }{
		"plain":           {key: "lock:k", single: "lock:k:fence", cluster: "{lock:k}:fence"},
		"already tagged":  {key: "{lock}:k", single: "{lock}:k:fence", cluster: "{lock}:k:fence"},
		"stray brace":     {key: "lock:a}b", single: "lock:a}b:fence"},
		"empty hash tag":  {key: "lock:{}k", single: "lock:{}k:fence"},
		"unclosed braces": {key: "lock:{k", single: "lock:{k:fence", cluster: "{lock:{k}:fence"},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, tc.single, fenceKey(tc.key, false))

			clustered := fenceKey(tc.key, true)
			test.EqOp(t, slots.SlotForKey(tc.key), slots.SlotForKey(clustered))
			if tc.cluster != "" {
				test.EqOp(t, tc.cluster, clustered)
			}
		})
	}
}

func TestLocker_Release(T *testing.T) {
	T.Parallel()

	T.Run("happy path", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 7, evalResult: 1}
		l := newUnitLocker(t, fc, nil)

		h, err := l.Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)
		must.NoError(t, h.Release(t.Context()))
		test.EqOp(t, "lock:k", fc.lastEvalKey)
	})

	T.Run("eval reports caller no longer holds lock", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 7, evalResult: 0}
		l := newUnitLocker(t, fc, nil)

		h, err := l.Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)
		must.ErrorIs(t, h.Release(t.Context()), distributedlock.ErrLockNotHeld)
	})

	T.Run("eval backend error trips breaker", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 7}
		// Acquire path: proceed + succeeded. Release path: failed, without asking.
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return false },
			SucceededFunc:     func() {},
			FailedFunc:        func() {},
		}
		l := newUnitLocker(t, fc, cb)

		h, err := l.Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)

		fc.evalErr = errors.New("eval boom")
		must.Error(t, h.Release(t.Context()))
		must.SliceLen(t, 1, cb.CannotProceedCalls())
		must.SliceLen(t, 1, cb.SucceededCalls())
		must.SliceLen(t, 1, cb.FailedCalls())
	})

	T.Run("an open circuit breaker does not block release", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 7, evalResult: 1}
		cb, trip := newTrippableBreaker()
		l := newUnitLocker(t, fc, cb)

		h, err := l.Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)

		trip()
		must.NoError(t, h.Release(t.Context()))
		test.EqOp(t, 1, fc.evalCalls)
		test.EqOp(t, "lock:k", fc.lastEvalKey)

		// Acquire, then the release: both outcomes are reported to the breaker.
		test.SliceLen(t, 2, cb.SucceededCalls())
	})
}

func TestLocker_Refresh(T *testing.T) {
	T.Parallel()

	T.Run("happy path updates TTL", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 7, evalResult: 1}
		l := newUnitLocker(t, fc, nil)

		h, err := l.Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)

		must.NoError(t, h.Refresh(t.Context(), 5*time.Minute))
		test.EqOp(t, 5*time.Minute, h.TTL())
	})

	T.Run("rounds a sub-millisecond TTL up", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 7, evalResult: 1}
		l := newUnitLocker(t, fc, nil)

		h, err := l.Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)

		// PEXPIRE with 0 would delete the lock and report success.
		must.NoError(t, h.Refresh(t.Context(), time.Microsecond))
		must.SliceLen(t, 2, fc.lastEvalArg)
		test.Eq(t, any(int64(1)), fc.lastEvalArg[1])
	})

	T.Run("rejects zero TTL", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 7}
		l := newUnitLocker(t, fc, nil)

		h, err := l.Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)
		must.ErrorIs(t, h.Refresh(t.Context(), 0), distributedlock.ErrInvalidTTL)
		// TTL must remain unchanged on failure.
		test.EqOp(t, time.Minute, h.TTL())
	})

	T.Run("eval reports caller no longer holds lock", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 7, evalResult: 0}
		l := newUnitLocker(t, fc, nil)

		h, err := l.Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)
		// Force the refresh script to "not held" by returning 0.
		must.ErrorIs(t, h.Refresh(t.Context(), 2*time.Minute), distributedlock.ErrLockNotHeld)
		test.EqOp(t, time.Minute, h.TTL())
	})

	T.Run("eval backend error trips breaker", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 7}
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return false },
			SucceededFunc:     func() {},
			FailedFunc:        func() {},
		}
		l := newUnitLocker(t, fc, cb)

		h, err := l.Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)

		fc.evalErr = errors.New("eval boom")
		must.Error(t, h.Refresh(t.Context(), 5*time.Minute))
		must.SliceLen(t, 2, cb.CannotProceedCalls())
		must.SliceLen(t, 1, cb.SucceededCalls())
		must.SliceLen(t, 1, cb.FailedCalls())
	})

	T.Run("blocked by circuit breaker", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{fence: 7}
		var cannotProceedCalls int
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool {
				cannotProceedCalls++
				return cannotProceedCalls > 1 // first call (Acquire) proceeds, second (Refresh) is blocked
			},
			SucceededFunc: func() {},
		}
		l := newUnitLocker(t, fc, cb)

		h, err := l.Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)
		must.ErrorIs(t, h.Refresh(t.Context(), time.Minute), circuitbreaking.ErrCircuitBroken)
		must.SliceLen(t, 2, cb.CannotProceedCalls())
		must.SliceLen(t, 1, cb.SucceededCalls())
	})
}

func TestLocker_PingClose(T *testing.T) {
	T.Parallel()

	T.Run("ping success", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{}
		l := newUnitLocker(t, fc, nil)
		must.NoError(t, l.Ping(t.Context()))
		test.EqOp(t, 1, fc.pingCalls)
	})

	T.Run("ping error", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{pingErr: errors.New("ping boom")}
		l := newUnitLocker(t, fc, nil)
		must.Error(t, l.Ping(t.Context()))
	})

	T.Run("close success", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{}
		l := newUnitLocker(t, fc, nil)
		must.NoError(t, l.Close())
		test.EqOp(t, 1, fc.closeCalls)
	})

	T.Run("close error", func(t *testing.T) {
		t.Parallel()
		fc := &fakeRedisClient{closeErr: errors.New("close boom")}
		l := newUnitLocker(t, fc, nil)
		must.Error(t, l.Close())
	})
}

func TestBuildRedisClient(T *testing.T) {
	T.Parallel()

	T.Run("single address builds standalone client", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Addresses: []string{"localhost:6379"}}
		c, err := buildRedisClient(cfg)
		must.NoError(t, err)
		must.NotNil(t, c)
		_, ok := c.(*redis.Client)
		test.True(t, ok)
		_ = c.Close()
	})

	T.Run("multiple addresses builds cluster client", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Addresses: []string{"localhost:6379", "localhost:6380"}}
		c, err := buildRedisClient(cfg)
		must.NoError(t, err)
		must.NotNil(t, c)
		_, ok := c.(*redis.ClusterClient)
		test.True(t, ok)
		_ = c.Close()
	})

	T.Run("Cluster builds cluster client for a single address", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Addresses: []string{"localhost:6379"}, Cluster: true}
		c, err := buildRedisClient(cfg)
		must.NoError(t, err)
		must.NotNil(t, c)
		_, ok := c.(*redis.ClusterClient)
		test.True(t, ok)
		_ = c.Close()
	})

	T.Run("no addresses is an error, not a nil client", func(t *testing.T) {
		t.Parallel()
		c, err := buildRedisClient(&Config{})
		test.Error(t, err)
		test.Nil(t, c)
	})
}

// --------- container-backed integration tests ---------

// TestRedisLocker_Conformance runs the shared distributedlock.Locker suite
// against a real redis. Every case that used to live here and is not below is
// in that suite now.
func TestRedisLocker_Conformance(T *testing.T) {
	T.Parallel()

	cfg := buildContainerBackedRedisConfig(T)

	// No deviations: the TTL is redis' own, and two Lockers against one server
	// contend exactly as two replicas would.
	distributedlocktest.Run(T, func(tb testing.TB) distributedlock.Locker {
		tb.Helper()

		l, err := NewRedisLocker(cfg, cbnoop.NewCircuitBreaker())
		must.NoError(tb, err)
		tb.Cleanup(func() { must.NoError(tb, l.Close()) })

		return l
	})
}

func TestRedisLocker_Container(T *testing.T) {
	T.Parallel()

	cfg := buildContainerBackedRedisConfig(T)

	// The one case the suite cannot express: it needs a second writer against
	// the same key, which only this provider's key layout makes reachable.
	T.Run("Release wrong owner returns ErrLockNotHeld", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		l := newTestLocker(t, cfg)
		key := "stolen_" + identifiers.New()

		lock, err := l.Acquire(ctx, key, time.Minute)
		must.NoError(t, err)

		// Forge a different owner by overwriting the value out-of-band.
		direct := directRedisClient(t, cfg)
		t.Cleanup(func() { _ = direct.Close() })
		must.NoError(t, direct.Set(ctx, "lock:"+key, "someone-else", time.Minute).Err())

		must.ErrorIs(t, lock.Release(ctx), distributedlock.ErrLockNotHeld)
	})

	T.Run("the token counter never expires", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		l := newTestLocker(t, cfg)
		key := "fence_ttl_" + identifiers.New()

		h, err := l.Acquire(ctx, key, time.Minute)
		must.NoError(t, err)
		must.NoError(t, h.Release(ctx))

		direct := directRedisClient(t, cfg)
		t.Cleanup(func() { _ = direct.Close() })

		count, err := direct.Get(ctx, "lock:"+key+":fence").Uint64()
		must.NoError(t, err)
		test.EqOp(t, h.Token(), count)

		// -1 is redis saying the key exists and has no expiry.
		ttl, err := direct.TTL(ctx, "lock:"+key+":fence").Result()
		must.NoError(t, err)
		test.EqOp(t, time.Duration(-1), ttl)
	})

	T.Run("an unfenced lock excludes a fenced one and leaves nothing behind", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		key := "unfenced_" + identifiers.New()

		l, err := NewRedisLocker(cfg, cbnoop.NewCircuitBreaker())
		must.NoError(t, err)
		t.Cleanup(func() { _ = l.Close() })

		direct := directRedisClient(t, cfg)
		t.Cleanup(func() { _ = direct.Close() })

		h, err := l.AcquireUnfenced(ctx, key, time.Minute)
		must.NoError(t, err)

		ttl, err := direct.PTTL(ctx, "lock:"+key).Result()
		must.NoError(t, err)
		test.Between(t, time.Duration(1), ttl, time.Minute)

		_, err = l.AcquireUnfenced(ctx, key, time.Minute)
		must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)
		_, err = l.Acquire(ctx, key, time.Minute)
		must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)

		must.NoError(t, h.Refresh(ctx, time.Minute))
		must.NoError(t, h.Release(ctx))

		left, err := direct.Keys(ctx, "*"+key+"*").Result()
		must.NoError(t, err)
		test.SliceEmpty(t, left)
	})

	T.Run("a counter that cannot be incremented does not strand the lock", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		l := newTestLocker(t, cfg)
		key := "fence_corrupt_" + identifiers.New()

		direct := directRedisClient(t, cfg)
		t.Cleanup(func() { _ = direct.Close() })
		must.NoError(t, direct.Set(ctx, "lock:"+key+":fence", "not a number", time.Minute).Err())

		_, err := l.Acquire(ctx, key, time.Minute)
		must.Error(t, err)
		test.False(t, errors.Is(err, distributedlock.ErrLockNotAcquired))

		exists, err := direct.Exists(ctx, "lock:"+key).Result()
		must.NoError(t, err)
		test.EqOp(t, int64(0), exists)
	})

	T.Run("a deleted key cancels an auto-refreshed fn within one interval", func(t *testing.T) {
		t.Parallel()
		key := "auto_refresh_deleted_" + identifiers.New()

		direct := directRedisClient(t, cfg)
		t.Cleanup(func() { _ = direct.Close() })

		const ttl = 3 * time.Second
		scoped, err := distributedlock.NewScopedLocker(newTestLocker(t, cfg),
			distributedlock.WithScopedLockTTL(ttl), distributedlock.WithAutoRefresh())
		must.NoError(t, err)

		err = scoped.WithLock(t.Context(), key, func(ctx context.Context) error {
			must.NoError(t, direct.Del(ctx, "lock:"+key).Err())
			deletedAt := time.Now()

			select {
			case <-ctx.Done():
			case <-time.After(10 * ttl):
				t.Error("fn was not told that its lock was lost")
			}

			// One interval is a third of the TTL; the rest is slack for a slow
			// host, still short of the TTL lapsing on its own.
			test.Less(t, ttl*2/3, time.Since(deletedAt))
			test.ErrorIs(t, context.Cause(ctx), distributedlock.ErrLockLost)

			return ctx.Err()
		})
		must.ErrorIs(t, err, distributedlock.ErrLockLost)
	})

	T.Run("Release behind an open circuit breaker deletes the key", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		key := "breaker_open_" + identifiers.New()

		cb, trip := newTrippableBreaker()
		l, err := NewRedisLocker(cfg, cb)
		must.NoError(t, err)
		t.Cleanup(func() { _ = l.Close() })

		h, err := l.Acquire(ctx, key, time.Minute)
		must.NoError(t, err)

		trip()
		must.NoError(t, h.Release(ctx))

		direct := directRedisClient(t, cfg)
		t.Cleanup(func() { _ = direct.Close() })
		exists, err := direct.Exists(ctx, "lock:"+key).Result()
		must.NoError(t, err)
		test.EqOp(t, int64(0), exists)
	})
}

// TestRedisLocker_Cluster_Container acquires through a cluster client, where a
// script whose keys do not share a slot is refused with CROSSSLOT.
func TestRedisLocker_Cluster_Container(T *testing.T) {
	T.Parallel()

	container := redistest.Start(T, redistest.WithClusterEnabled())
	address := redistest.Address(T, container)
	ctx := T.Context()

	host, port, err := net.SplitHostPort(address)
	must.NoError(T, err)
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	must.NoError(T, err)

	direct := redis.NewClient(&redis.Options{Addr: address})
	T.Cleanup(func() { _ = direct.Close() })

	// One node owning every slot, announcing the address it is reachable at from
	// out here rather than its own inside the container.
	must.NoError(T, direct.ConfigSet(ctx, "cluster-announce-ip", ips[0].String()).Err())
	must.NoError(T, direct.ConfigSet(ctx, "cluster-announce-port", port).Err())
	must.NoError(T, direct.ClusterAddSlotsRange(ctx, 0, slots.SlotCount-1).Err())

	must.Wait(T, wait.InitialSuccess(
		wait.BoolFunc(func() bool {
			info, infoErr := direct.ClusterInfo(ctx).Result()

			return infoErr == nil && strings.Contains(info, "cluster_state:ok")
		}),
		wait.Timeout(30*time.Second),
		wait.Gap(100*time.Millisecond),
	))

	// Both ways of selecting the cluster client.
	for name, cfg := range map[string]*Config{
		"inferred from two addresses":   {Addresses: []string{address, address}, KeyPrefix: "inferred:"},
		"declared for a single address": {Addresses: []string{address}, Cluster: true, KeyPrefix: "declared:"},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			l, lockerErr := NewRedisLocker(cfg, cbnoop.NewCircuitBreaker())
			must.NoError(t, lockerErr)
			t.Cleanup(func() { _ = l.Close() })
			must.True(t, l.isCluster)

			for _, key := range []string{"plain", "{tagged}:key", "stray}brace", "empty{}tag"} {
				t.Run(key, func(t *testing.T) {
					t.Parallel()

					var last uint64
					for range 3 {
						h, acquireErr := l.Acquire(t.Context(), key, time.Minute)
						must.NoError(t, acquireErr)
						must.Greater(t, last, h.Token())
						last = h.Token()
						must.NoError(t, h.Release(t.Context()))
					}
				})
			}
		})
	}
}
