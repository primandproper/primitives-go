package featureflagscfg

import (
	"errors"
	"net/http"
	"reflect"
	"testing"

	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/featureflags/launchdarkly"
	"github.com/primandproper/primitives-go/v3/featureflags/posthog"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			LaunchDarkly: &launchdarkly.Config{
				SDKKey:      config.Secret(t.Name()),
				InitTimeout: 123,
			},
			Provider: ProviderLaunchDarkly,
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with empty provider for noop", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider: "",
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with invalid provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider: "invalid_provider",
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with posthog provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			PostHog: &posthog.Config{
				ProjectAPIKey:  config.Secret(t.Name()),
				PersonalAPIKey: config.Secret(t.Name()),
			},
			Provider: ProviderPostHog,
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with launchdarkly provider missing config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider: ProviderLaunchDarkly,
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with posthog provider missing config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider: ProviderPostHog,
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	// env:",init" allocates every provider's sub-config, so a config loaded from
	// the environment for one provider carries the others empty. Defaulting must
	// not make an empty one look configured, and so required.
	T.Run("with posthog provider and the empty launchdarkly sub-config env loading leaves", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			LaunchDarkly: &launchdarkly.Config{},
			PostHog: &posthog.Config{
				ProjectAPIKey:  "project-key",
				PersonalAPIKey: "personal-key",
			},
			Provider: ProviderPostHog,
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with noop provider and the empty sub-configs env loading leaves", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			LaunchDarkly: &launchdarkly.Config{},
			PostHog:      &posthog.Config{},
			Provider:     ProviderNoop,
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with launchdarkly provider and a negative init timeout", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			LaunchDarkly: &launchdarkly.Config{
				SDKKey:      "sdk-key",
				InitTimeout: -1,
			},
			Provider: ProviderLaunchDarkly,
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})
}

func TestConfig_envTags(T *testing.T) {
	T.Parallel()

	T.Run("launchdarkly sub-config prefix separates cleanly from field names", func(t *testing.T) {
		t.Parallel()

		field, ok := reflect.TypeFor[Config]().FieldByName("LaunchDarkly")
		must.True(t, ok)
		// ",init" (not "init") is the option syntax that allocates the nil pointer sub-config.
		test.EqOp(t, ",init", field.Tag.Get("env"))
		// Trailing underscore keeps the prefix separated from nested field env names.
		test.EqOp(t, "LAUNCH_DARKLY_", field.Tag.Get("envPrefix"))

		sdkKey, ok := reflect.TypeFor[launchdarkly.Config]().FieldByName("SDKKey")
		must.True(t, ok)
		test.EqOp(t, "SDK_KEY", sdkKey.Tag.Get("env"))

		// Combined, the SDK key env var resolves to LAUNCH_DARKLY_SDK_KEY, not LAUNCH_DARKLYSDK_KEY.
		test.EqOp(t, "LAUNCH_DARKLY_SDK_KEY", field.Tag.Get("envPrefix")+sdkKey.Tag.Get("env"))
	})

	T.Run("pointer sub-configs use the init option", func(t *testing.T) {
		t.Parallel()

		for _, fieldName := range []string{"LaunchDarkly", "PostHog"} {
			field, ok := reflect.TypeFor[Config]().FieldByName(fieldName)
			must.True(t, ok)
			test.EqOp(t, ",init", field.Tag.Get("env"))
		}
	})
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("defaults the circuit breaker", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}.WithDefaults()

		test.EqOp(t, circuitbreakingcfg.DefaultName, cfg.CircuitBreaker.Name)
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{Provider: ProviderNoop}
		_ = cfg.WithDefaults()

		test.Eq(t, Config{Provider: ProviderNoop}, cfg)
	})

	T.Run("defaults a present launchdarkly sub-config through a copy", func(t *testing.T) {
		t.Parallel()

		ld := &launchdarkly.Config{SDKKey: "sdk-key"}
		cfg := Config{LaunchDarkly: ld, Provider: ProviderLaunchDarkly}.WithDefaults()

		must.NotNil(t, cfg.LaunchDarkly)
		test.EqOp(t, launchdarkly.DefaultInitTimeout, cfg.LaunchDarkly.InitTimeout.Duration())
		test.Zero(t, ld.InitTimeout, test.Sprint("WithDefaults wrote through the caller's pointer"))
	})

	T.Run("leaves an absent launchdarkly sub-config absent", func(t *testing.T) {
		t.Parallel()

		test.Nil(t, Config{Provider: ProviderNoop}.WithDefaults().LaunchDarkly)
	})
}

func TestConfig_NewFeatureFlagManager(T *testing.T) {
	T.Parallel()

	T.Run("with default/noop provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderNoop,
		}

		ffm, err := cfg.NewFeatureFlagManager(t.Context(), http.DefaultClient, cbnoop.NewCircuitBreaker())
		must.NoError(t, err)
		must.NotNil(t, ffm)

		// Built from a defaulted copy; the receiver is as the caller wrote it.
		test.Eq(t, &Config{Provider: ProviderNoop}, cfg)
	})

	// A manager that answers "off" for everything looks like a quiet rollout, so
	// it has to be asked for by name.
	T.Run("with an empty provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ""}

		ffm, err := cfg.NewFeatureFlagManager(t.Context(), http.DefaultClient, cbnoop.NewCircuitBreaker())
		test.Error(t, err)
		test.Nil(t, ffm)
	})

	T.Run("with unknown provider is an error", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: "something_unknown",
		}

		ffm, err := cfg.NewFeatureFlagManager(t.Context(), http.DefaultClient, cbnoop.NewCircuitBreaker())
		test.Error(t, err)
		test.Nil(t, ffm)
	})

	T.Run("with launchdarkly provider but nil config", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderLaunchDarkly,
		}

		ffm, err := cfg.NewFeatureFlagManager(t.Context(), http.DefaultClient, cbnoop.NewCircuitBreaker())
		must.Error(t, err)
		must.Nil(t, ffm)
	})

	T.Run("with posthog provider but nil config", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderPostHog,
		}

		ffm, err := cfg.NewFeatureFlagManager(t.Context(), http.DefaultClient, cbnoop.NewCircuitBreaker())
		must.Error(t, err)
		must.Nil(t, ffm)
	})

	T.Run("with provider string that has whitespace and mixed case", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: "  LAUNCHDARKLY  ",
		}

		// Will fail because LaunchDarkly config is nil, but proves the normalization works
		ffm, err := cfg.NewFeatureFlagManager(t.Context(), http.DefaultClient, cbnoop.NewCircuitBreaker())
		must.Error(t, err)
		must.Nil(t, ffm)
	})
}

// TestNewFeatureFlagManager is not parallel because it uses the circuit breaker subsystem
// which has a known race condition in the core library.
//
//nolint:paralleltest // see comment above
func TestNewFeatureFlagManager(T *testing.T) {
	T.Run("with noop provider", func(t *testing.T) {
		ctx := t.Context()
		cfg := &Config{
			Provider: ProviderNoop,
		}

		ffm, err := NewFeatureFlagManager(ctx, cfg, http.DefaultClient)
		must.NoError(t, err)
		must.NotNil(t, ffm)
	})

	T.Run("with circuit breaker error", func(t *testing.T) {
		ctx := t.Context()
		cbCfg := circuitbreakingcfg.Config{}.WithDefaults()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, circuitbreakingcfg.TrippedCounterName, counterName)
				return &metricsmock.Int64CounterMock{}, errors.New("arbitrary")
			},
		}

		cfg := &Config{
			Provider:       "",
			CircuitBreaker: cbCfg,
		}

		ffm, err := NewFeatureFlagManager(ctx, cfg, http.DefaultClient, WithMetricsProvider(mp))
		must.Error(t, err)
		must.Nil(t, ffm)

		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})
}
