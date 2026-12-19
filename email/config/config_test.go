package emailcfg

import (
	"fmt"
	"net/http"
	"testing"

	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/email/mailgun"
	"github.com/primandproper/primitives-go/v3/email/mailjet"
	"github.com/primandproper/primitives-go/v3/email/postmark"
	"github.com/primandproper/primitives-go/v3/email/resend"
	"github.com/primandproper/primitives-go/v3/email/sendgrid"
	"github.com/primandproper/primitives-go/v3/email/ses"
	"github.com/primandproper/primitives-go/v3/errors"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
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
			Provider: ProviderSendgrid,
			Sendgrid: &sendgrid.Config{APIToken: config.Secret(t.Name())},
		}

		must.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with invalid token", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider: "sendgrid",
		}

		must.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("mailgun provider requires config", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderMailgun}
		must.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("mailjet provider requires config", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderMailjet}
		must.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("resend provider requires config", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderResend}
		must.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("postmark provider requires config", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderPostmark}
		must.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("ses provider requires config", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderSES}
		must.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("unknown provider fails validation", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: "sendgird"}
		must.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("empty provider is rejected", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ""}
		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("the noop provider is a valid choice", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderNoop}
		must.NoError(t, cfg.ValidateWithContext(t.Context()))
	})
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}.WithDefaults()
		test.NotEq(t, "", cfg.CircuitBreaker.Name)
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{Provider: ProviderNoop}
		_ = cfg.WithDefaults()

		test.Eq(t, Config{Provider: ProviderNoop}, cfg)
	})
}

func TestConfig_NewEmailer(T *testing.T) {
	T.Parallel()

	allProviders := []string{
		ProviderSendgrid,
		ProviderMailgun,
		ProviderMailjet,
		ProviderResend,
		ProviderPostmark,
	}

	for _, provider := range allProviders {
		T.Run(fmt.Sprintf("with %s", provider), func(t *testing.T) {
			t.Parallel()

			logger := loggingnoop.NewLogger()
			newConfig := func() *Config {
				return &Config{
					Provider: provider,
					Sendgrid: &sendgrid.Config{APIToken: config.Secret(t.Name())},
					Mailgun:  &mailgun.Config{PrivateAPIKey: config.Secret(t.Name()), Domain: t.Name()},
					Mailjet:  &mailjet.Config{APIKey: config.Secret(t.Name()), SecretKey: config.Secret(t.Name())},
					Resend:   &resend.Config{APIToken: config.Secret(t.Name())},
					Postmark: &postmark.Config{ServerToken: config.Secret(t.Name())},
				}
			}
			cfg := newConfig()

			actual, err := NewEmailer(t.Context(), cfg, &http.Client{}, WithCircuitBreaker(cbnoop.NewCircuitBreaker()), nil, WithLogger(logger))
			test.NotNil(t, actual)
			test.NoError(t, err)

			// Built from a defaulted copy; the caller's config is as written.
			test.Eq(t, newConfig(), cfg)
		})
	}

	T.Run("with ses provider", func(t *testing.T) {
		t.Parallel()

		logger := loggingnoop.NewLogger()
		cfg := &Config{
			Provider: ProviderSES,
			SES:      &ses.Config{Region: "us-east-1"},
		}

		actual, err := NewEmailer(t.Context(), cfg, &http.Client{}, WithCircuitBreaker(cbnoop.NewCircuitBreaker()), nil, WithLogger(logger))
		test.NotNil(t, actual)
		test.NoError(t, err)
	})

	// Outbound mail disappearing because PROVIDER was unset is the failure this
	// guards; noop is still reachable, but only by name.
	T.Run("with an empty provider", func(t *testing.T) {
		t.Parallel()

		logger := loggingnoop.NewLogger()
		cfg := &Config{Provider: ""}

		actual, err := NewEmailer(t.Context(), cfg, &http.Client{}, WithCircuitBreaker(cbnoop.NewCircuitBreaker()), nil, WithLogger(logger))
		test.Error(t, err)
		test.Nil(t, actual)
	})

	T.Run("with an unknown provider", func(t *testing.T) {
		t.Parallel()

		logger := loggingnoop.NewLogger()
		cfg := &Config{Provider: "smtp"}

		actual, err := NewEmailer(t.Context(), cfg, &http.Client{}, WithCircuitBreaker(cbnoop.NewCircuitBreaker()), nil, WithLogger(logger))
		test.ErrorIs(t, err, errors.ErrUnknownProvider)
		test.Nil(t, actual)
	})

	T.Run("with the noop provider", func(t *testing.T) {
		t.Parallel()

		logger := loggingnoop.NewLogger()
		cfg := &Config{Provider: ProviderNoop}

		actual, err := NewEmailer(t.Context(), cfg, &http.Client{}, WithCircuitBreaker(cbnoop.NewCircuitBreaker()), nil, WithLogger(logger))
		test.NoError(t, err)
		test.NotNil(t, actual)
	})
}

func TestNewEmailer(T *testing.T) {
	T.Parallel()

	T.Run("with the noop provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderNoop}
		cfg.CircuitBreaker.Name = t.Name()

		emailer, err := NewEmailer(
			t.Context(),
			cfg,
			&http.Client{},
		)
		must.NoError(t, err)
		test.NotNil(t, emailer)
	})

	T.Run("with sendgrid provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderSendgrid,
			Sendgrid: &sendgrid.Config{APIToken: config.Secret(t.Name())},
		}
		cfg.CircuitBreaker.Name = t.Name()

		emailer, err := NewEmailer(
			t.Context(),
			cfg,
			&http.Client{},
		)
		must.NoError(t, err)
		test.NotNil(t, emailer)
	})

	T.Run("circuit breaker init failure", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderNoop}
		cfg.CircuitBreaker.Name = "email-breaker"
		cfg.CircuitBreaker.ErrorRate = 50
		cfg.CircuitBreaker.MinimumSampleThreshold = 10

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, circuitbreakingcfg.TrippedCounterName, counterName)
				return &metricsmock.Int64CounterMock{}, fmt.Errorf("counter init failure")
			},
		}

		emailer, err := NewEmailer(
			t.Context(),
			cfg,
			&http.Client{},
			WithMetricsProvider(mp),
		)
		must.Error(t, err)
		test.Nil(t, emailer)

		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})
}
