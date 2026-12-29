package posthog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/metrics/metricstest"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"

	"github.com/posthog/posthog-go"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
)

// newRecordingReporter builds an EventReporter with a RecordingObserver swapped
// in, so a test can both drive the c and assert which fields it observed.
func newRecordingReporter(t *testing.T, apiKey string) (*EventReporter, *observability.RecordingObserver) {
	t.Helper()

	c, err := NewEventReporter(apiKey, cbnoop.NewCircuitBreaker())
	must.NoError(t, err)
	must.NotNil(t, c)

	obs := observability.NewRecordingObserver()
	c.o11y = obs

	return c, obs
}

func TestNewEventReporter(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{APIKey: config.Secret(t.Name())}

		collector, err := NewEventReporter(cfg.APIKey.Reveal(), cbnoop.NewCircuitBreaker())
		must.NoError(t, err)
		must.NotNil(t, collector)
	})

	T.Run("with empty API key", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		collector, err := NewEventReporter(cfg.APIKey.Reveal(), cbnoop.NewCircuitBreaker())
		must.Error(t, err)
		must.Nil(t, collector)
	})

	T.Run("with error creating event counter", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, name+"_events", counterName)
				return metricstest.Int64Counter(t, "x"), errors.New("arbitrary")
			},
		}

		collector, err := NewEventReporter(t.Name(), cbnoop.NewCircuitBreaker(), WithMetricsProvider(mp))
		must.Error(t, err)
		must.Nil(t, collector)

		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})

	T.Run("with error creating error counter", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				switch counterName {
				case name + "_events":
					return metricstest.Int64Counter(t, "x"), nil
				case name + "_errors":
					return metricstest.Int64Counter(t, "x"), errors.New("arbitrary")
				}
				t.Fatalf("unexpected NewInt64Counter call: %q", counterName)
				return nil, nil
			},
		}

		collector, err := NewEventReporter(t.Name(), cbnoop.NewCircuitBreaker(), WithMetricsProvider(mp))
		must.Error(t, err)
		must.Nil(t, collector)

		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
	})
}

func TestNewEventReporter_deliverySettings(T *testing.T) {
	T.Parallel()

	// build constructs a reporter with the given options and returns the SDK
	// config it was built from.
	build := func(t *testing.T, cb circuitbreaking.CircuitBreaker, opts ...Option) (*EventReporter, posthog.Config, error) {
		t.Helper()

		var (
			seen     posthog.Config
			observed bool
		)
		opts = append(opts, withSDKConfigObserver(func(c posthog.Config) {
			seen = c
			observed = true
		}))

		r, err := NewEventReporter(t.Name(), cb, opts...)
		if r != nil {
			// t.Context() is canceled by the time a cleanup runs.
			t.Cleanup(func() { test.NoError(t, r.Close(context.WithoutCancel(t.Context()))) })
		}
		if err == nil {
			must.True(t, observed)
		}

		return r, seen, err
	}

	T.Run("unset options keep the SDK defaults", func(t *testing.T) {
		t.Parallel()

		r, seen, err := build(t, cbnoop.NewCircuitBreaker())
		must.NoError(t, err)
		must.NotNil(t, r)

		test.EqOp(t, "", seen.Endpoint)
		test.EqOp(t, time.Duration(0), seen.Interval)
		test.EqOp(t, 0, seen.BatchSize)
	})

	T.Run("options reach the SDK config", func(t *testing.T) {
		t.Parallel()

		r, seen, err := build(t, cbnoop.NewCircuitBreaker(),
			WithEndpoint("https://eu.posthog.com"),
			WithFlushInterval(42*time.Second),
			WithBatchSize(17),
		)
		must.NoError(t, err)
		must.NotNil(t, r)

		test.EqOp(t, "https://eu.posthog.com", seen.Endpoint)
		test.EqOp(t, 42*time.Second, seen.Interval)
		test.EqOp(t, 17, seen.BatchSize)
	})

	T.Run("the delivery callback drives the given circuit breaker", func(t *testing.T) {
		t.Parallel()

		cb := &circuitbreakingmock.CircuitBreakerMock{
			SucceededFunc: func() {},
			FailedFunc:    func() {},
		}

		r, seen, err := build(t, cb, WithFlushInterval(time.Second), WithBatchSize(1))
		must.NoError(t, err)
		must.NotNil(t, r)

		callback, ok := seen.Callback.(*breakerCallback)
		must.True(t, ok)

		callback.Success(nil)
		callback.Failure(nil, errors.New("delivery failed"))

		test.SliceLen(t, 1, cb.SucceededCalls())
		test.SliceLen(t, 1, cb.FailedCalls())
	})

	for _, interval := range []time.Duration{0, -time.Second} {
		T.Run(fmt.Sprintf("a flush interval of %s is refused", interval), func(t *testing.T) {
			t.Parallel()

			r, _, err := build(t, cbnoop.NewCircuitBreaker(), WithFlushInterval(interval))
			test.ErrorIs(t, err, ErrInvalidFlushInterval)
			test.Nil(t, r)
		})
	}

	for _, size := range []int{0, -1} {
		T.Run(fmt.Sprintf("a batch size of %d is refused", size), func(t *testing.T) {
			t.Parallel()

			r, _, err := build(t, cbnoop.NewCircuitBreaker(), WithBatchSize(size))
			test.ErrorIs(t, err, ErrInvalidBatchSize)
			test.Nil(t, r)
		})
	}
}

func TestNewEventReporter_deliveryReachesTheBreaker(T *testing.T) {
	T.Parallel()

	T.Run("a delivered event is a success on the breaker", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(ts.Close)

		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return false },
			SucceededFunc:     func() {},
		}

		r, err := NewEventReporter(t.Name(), cb,
			WithEndpoint(ts.URL),
			WithBatchSize(1),
			WithFlushInterval(time.Hour),
		)
		must.NoError(t, err)
		must.NotNil(t, r)

		must.NoError(t, r.EventOccurred(t.Context(), "event", "user", nil))
		// Close is the final flush, and returns once the delivery callbacks have run.
		must.NoError(t, r.Close(t.Context()))

		test.SliceNotEmpty(t, cb.SucceededCalls())
	})
}

func TestBreakerCallback(T *testing.T) {
	T.Parallel()

	T.Run("Success drives the circuit breaker", func(t *testing.T) {
		t.Parallel()

		cb := &circuitbreakingmock.CircuitBreakerMock{SucceededFunc: func() {}}
		cbk := &breakerCallback{
			circuitBreaker: cb,
			errorCounter:   metricstest.Int64Counter(t, name+"_errors"),
			logger:         loggingnoop.NewLogger(),
		}

		cbk.Success(nil)

		test.SliceLen(t, 1, cb.SucceededCalls())
	})

	T.Run("Success tolerates a nil circuit breaker", func(t *testing.T) {
		t.Parallel()

		cbk := &breakerCallback{
			errorCounter: metricstest.Int64Counter(t, name+"_errors"),
			logger:       loggingnoop.NewLogger(),
		}

		test.NotPanic(t, func() { cbk.Success(nil) })
	})

	T.Run("Failure records the error and trips the circuit breaker", func(t *testing.T) {
		t.Parallel()

		cb := &circuitbreakingmock.CircuitBreakerMock{FailedFunc: func() {}}
		cbk := &breakerCallback{
			circuitBreaker: cb,
			errorCounter:   metricstest.Int64Counter(t, name+"_errors"),
			logger:         loggingnoop.NewLogger(),
		}

		cbk.Failure(nil, errors.New("delivery failed"))

		test.SliceLen(t, 1, cb.FailedCalls())
	})

	T.Run("Failure tolerates a nil circuit breaker", func(t *testing.T) {
		t.Parallel()

		cbk := &breakerCallback{
			errorCounter: metricstest.Int64Counter(t, name+"_errors"),
			logger:       loggingnoop.NewLogger(),
		}

		test.NotPanic(t, func() { cbk.Failure(nil, errors.New("delivery failed")) })
	})
}

func TestPostHogEventReporter_Close(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{APIKey: config.Secret(t.Name())}

		collector, err := NewEventReporter(cfg.APIKey.Reveal(), cbnoop.NewCircuitBreaker())
		must.NoError(t, err)
		must.NotNil(t, collector)

		_ = collector.Close(t.Context())
	})
}

func TestPostHogEventReporter_AddUser(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		exampleUserID := identifiers.New()
		properties := map[string]any{
			"test.name": t.Name(),
		}

		c, obs := newRecordingReporter(t, t.Name())

		must.NoError(t, c.AddUser(ctx, exampleUserID, properties))

		obs.ObservedOperationWithData(t, map[string]any{
			keys.UserIDKey: exampleUserID,
		})
	})

	T.Run("with error enqueueing", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		properties := map[string]any{
			"test.name": t.Name(),
		}

		c, obs := newRecordingReporter(t, t.Name())

		// An empty distinct ID fails the client's Validate, exercising the error path.
		must.Error(t, c.AddUser(ctx, "", properties))

		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.UserIDKey: "",
		})
		must.SliceLen(t, 1, op.Errors)
	})
}

func TestPostHogEventReporter_EventOccurred(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		exampleUserID := identifiers.New()
		properties := map[string]any{
			"test.name": t.Name(),
		}

		c, obs := newRecordingReporter(t, t.Name())

		must.NoError(t, c.EventOccurred(ctx, t.Name(), exampleUserID, properties))

		obs.ObservedOperationWithData(t, map[string]any{
			keys.UserIDKey: exampleUserID,
			"event":        t.Name(),
		})
	})

	T.Run("with error enqueueing", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		exampleUserID := identifiers.New()
		properties := map[string]any{
			"test.name": t.Name(),
		}

		c, obs := newRecordingReporter(t, t.Name())

		// An empty event fails the client's Validate, exercising the error path.
		must.Error(t, c.EventOccurred(ctx, "", exampleUserID, properties))

		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.UserIDKey: exampleUserID,
			"event":        "",
		})
		must.SliceLen(t, 1, op.Errors)
	})
}

func TestPostHogEventReporter_EventOccurredAnonymous(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		exampleAnonymousID := identifiers.New()
		properties := map[string]any{
			"test.name": t.Name(),
		}

		c, obs := newRecordingReporter(t, t.Name())

		must.NoError(t, c.EventOccurredAnonymous(ctx, t.Name(), exampleAnonymousID, properties))

		obs.ObservedOperationWithData(t, map[string]any{
			"anonymous_id": exampleAnonymousID,
			"event":        t.Name(),
		})
	})

	T.Run("with error enqueueing", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		exampleAnonymousID := identifiers.New()
		properties := map[string]any{
			"test.name": t.Name(),
		}

		c, obs := newRecordingReporter(t, t.Name())

		// An empty event fails the client's Validate, exercising the error path.
		must.Error(t, c.EventOccurredAnonymous(ctx, "", exampleAnonymousID, properties))

		op := obs.ObservedOperationWithData(t, map[string]any{
			"anonymous_id": exampleAnonymousID,
			"event":        "",
		})
		must.SliceLen(t, 1, op.Errors)
	})
}
