package circuitbreakingcfg

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	"github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()

		cfg := &Config{
			Name:                   t.Name(),
			ErrorRate:              0.99,
			MinimumSampleThreshold: 123,
		}

		err := cfg.ValidateWithContext(ctx)
		test.NoError(t, err)
	})

	T.Run("with missing name", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()

		// An unset name is defaulted before the Required rule reads it, so the
		// documented flow of loading a config and then validating it accepts the
		// common case of an unnamed breaker.
		cfg := &Config{
			Name:      "",
			ErrorRate: 0.99,
		}

		err := cfg.ValidateWithContext(ctx)
		test.NoError(t, err)
	})

	T.Run("zero value", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, (&Config{}).ValidateWithContext(t.Context()))
	})

	T.Run("with negative error rate", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{ErrorRate: -1}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with an error rate that is not a number", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{ErrorRate: math.NaN()}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with negative open duration", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{OpenDuration: config.Duration(-time.Second)}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with error rate exceeding max", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()

		cfg := &Config{
			Name:      t.Name(),
			ErrorRate: 200,
		}

		err := cfg.ValidateWithContext(ctx)
		test.Error(t, err)
	})
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("with empty config", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}.WithDefaults()

		test.EqOp(t, "UNKNOWN", cfg.Name)
		test.EqOp(t, float64(50), cfg.ErrorRate)
		test.EqOp(t, uint64(20), cfg.MinimumSampleThreshold)
		test.EqOp(t, config.Duration(10*time.Second), cfg.OpenDuration)
	})

	T.Run("does not override set values", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			Name:                   "test",
			ErrorRate:              50.0,
			MinimumSampleThreshold: 500,
			OpenDuration:           config.Duration(time.Minute),
		}.WithDefaults()

		test.EqOp(t, "test", cfg.Name)
		test.EqOp(t, 50.0, cfg.ErrorRate)
		test.EqOp(t, uint64(500), cfg.MinimumSampleThreshold)
		test.EqOp(t, config.Duration(time.Minute), cfg.OpenDuration)
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}
		_ = cfg.WithDefaults()

		test.EqOp(t, Config{}, cfg)
	})
}

func TestNewCircuitBreaker_LeavesTheConfigAlone(t *testing.T) {
	t.Parallel()

	cfg := &Config{}

	cb, err := NewCircuitBreaker(t.Context(), cfg)
	must.NoError(t, err)
	must.NotNil(t, cb)

	test.EqOp(t, Config{}, *cfg)
}

func TestNewCircuitBreakerFromConfig(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		ctx := t.Context()

		cb, err := NewCircuitBreaker(ctx, cfg)
		test.NotNil(t, cb)
		test.NoError(t, err)
	})

	T.Run("with metric attributes", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		ctx := t.Context()

		cb, err := NewCircuitBreaker(ctx, cfg,
			WithMetricAttributes(attribute.String("partition", "123")),
		)
		test.NotNil(t, cb)
		test.NoError(t, err)
	})

	T.Run("with error providing first metric", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		ctx := t.Context()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, TrippedCounterName, counterName)
				return &metricsmock.Int64CounterMock{}, errors.New("arbitrary")
			},
		}

		cb, err := NewCircuitBreaker(ctx, cfg, WithMetricsProvider(mp))
		test.Nil(t, cb)
		test.Error(t, err)

		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})

	T.Run("with error providing second metric", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		ctx := t.Context()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				switch counterName {
				case TrippedCounterName:
					return &metricsmock.Int64CounterMock{}, nil
				case FailedCounterName:
					return &metricsmock.Int64CounterMock{}, errors.New("arbitrary")
				}
				t.Fatalf("unexpected NewInt64Counter call: %q", counterName)
				return nil, nil
			},
		}

		cb, err := NewCircuitBreaker(ctx, cfg, WithMetricsProvider(mp))
		test.Nil(t, cb)
		test.Error(t, err)

		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
	})

	T.Run("with error providing third metric", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		ctx := t.Context()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				switch counterName {
				case TrippedCounterName,
					FailedCounterName:
					return &metricsmock.Int64CounterMock{}, nil
				case ResetCounterName:
					return &metricsmock.Int64CounterMock{}, errors.New("arbitrary")
				}
				t.Fatalf("unexpected NewInt64Counter call: %q", counterName)
				return nil, nil
			},
		}

		cb, err := NewCircuitBreaker(ctx, cfg, WithMetricsProvider(mp))
		test.Nil(t, cb)
		test.Error(t, err)

		test.SliceLen(t, 3, mp.NewInt64CounterCalls())
	})
}

func TestEnsureCircuitBreaker(T *testing.T) {
	T.Parallel()

	T.Run("with nil breaker", func(t *testing.T) {
		t.Parallel()

		actual := EnsureCircuitBreaker(nil)
		test.NotNil(t, actual)
	})

	T.Run("with non-nil breaker", func(t *testing.T) {
		t.Parallel()

		var input circuitbreaking.CircuitBreaker = noop.NewCircuitBreaker()
		actual := EnsureCircuitBreaker(input)
		test.Eq(t, input, actual)
	})
}

func TestConfig_NewCircuitBreaker(T *testing.T) {
	T.Parallel()

	T.Run("with nil config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		var cfg *Config
		cb, err := NewCircuitBreaker(ctx, cfg)
		test.Nil(t, cb)
		test.Error(t, err)
	})

	// An invalid config used to yield a noop breaker and a nil error: protection
	// that reads as wired and never trips.
	T.Run("with invalid config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Name:      "",
			ErrorRate: 200,
		}

		cb, err := NewCircuitBreaker(ctx, cfg)
		test.Error(t, err)
		test.Nil(t, cb)
	})

	T.Run("with only an unset name still provides a real breaker", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		// Defaults are applied before validation, so an unset NAME defaults to
		// "UNKNOWN" and passes the Required check instead of degrading to a noop.
		cfg := &Config{Name: ""}

		cb, err := NewCircuitBreaker(ctx, cfg)
		test.NoError(t, err)
		_, isReal := cb.(*baseImplementation)
		test.True(t, isReal)
	})

	T.Run("with nil metrics provider does not panic", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{Name: "cb"}

		cb, err := NewCircuitBreaker(ctx, cfg, nil)
		test.NoError(t, err)
		_, isReal := cb.(*baseImplementation)
		test.True(t, isReal)
	})
}

func TestBaseImplementation(T *testing.T) {
	T.Parallel()

	T.Run("Failed", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Name:                   t.Name(),
			ErrorRate:              99,
			MinimumSampleThreshold: 1000,
		}

		cb, err := NewCircuitBreaker(ctx, cfg)
		test.NotNil(t, cb)
		test.NoError(t, err)

		cb.Failed()
	})

	T.Run("Succeeded", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Name:                   t.Name(),
			ErrorRate:              99,
			MinimumSampleThreshold: 1000,
		}

		cb, err := NewCircuitBreaker(ctx, cfg)
		test.NotNil(t, cb)
		test.NoError(t, err)

		cb.Succeeded()
	})

	T.Run("CanProceed", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Name:                   t.Name(),
			ErrorRate:              99,
			MinimumSampleThreshold: 1000,
		}

		cb, err := NewCircuitBreaker(ctx, cfg)
		test.NotNil(t, cb)
		test.NoError(t, err)

		test.True(t, cb.CanProceed())
	})

	T.Run("CannotProceed", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Name:                   t.Name(),
			ErrorRate:              99,
			MinimumSampleThreshold: 1000,
		}

		cb, err := NewCircuitBreaker(ctx, cfg)
		test.NotNil(t, cb)
		test.NoError(t, err)

		test.False(t, cb.CannotProceed())
	})
}

func TestCircuitBreaker_Integration(T *testing.T) {
	T.Parallel()

	T.Run("trips when the percentage error rate is exceeded", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		// ErrorRate is a percentage: 50 means trip at a 50% error rate. Under the old
		// fraction-vs-percent bug this was compared against ErrorRate() (a 0–1 fraction)
		// and could never be satisfied, so the breaker never tripped.
		cfg := &Config{
			Name:                   t.Name(),
			ErrorRate:              50,
			MinimumSampleThreshold: 2,
		}

		cb, err := NewCircuitBreaker(ctx, cfg)
		test.NoError(t, err)
		test.NotNil(t, cb)

		test.True(t, cb.CanProceed())
		cb.Failed()
		cb.Failed()
		test.True(t, cb.CannotProceed())
	})
}

//nolint:paralleltest // identityFor draws from a process-wide counter
func Test_identityFor(T *testing.T) {
	T.Run("a configured name is the identity", func(t *testing.T) {
		test.EqOp(t, "payments", identityFor("payments"))
	})

	T.Run("two unnamed breakers are two identities", func(t *testing.T) {
		first, second := identityFor(DefaultName), identityFor(DefaultName)

		test.NotEqOp(t, first, second)
		test.StrHasPrefix(t, DefaultName+"_", first)
		test.StrHasPrefix(t, DefaultName+"_", second)
	})
}

func Test_options_addOptions(T *testing.T) {
	T.Parallel()

	T.Run("every measurement carries the breaker's name", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithMetricAttributes(attribute.String("partition", "123"))})

		attrs := metric.NewAddConfig(o.addOptions("payments")).Attributes()

		name, ok := attrs.Value(NameAttributeKey)
		must.True(t, ok)
		test.EqOp(t, "payments", name.AsString())

		// The caller's own attributes survive alongside it.
		partition, ok := attrs.Value("partition")
		must.True(t, ok)
		test.EqOp(t, "123", partition.AsString())
	})

	T.Run("the name is there even with no caller attributes", func(t *testing.T) {
		t.Parallel()

		attrs := metric.NewAddConfig(newOptions(nil).addOptions("payments")).Attributes()

		name, ok := attrs.Value(NameAttributeKey)
		must.True(t, ok)
		test.EqOp(t, "payments", name.AsString())
	})
}
