package capitalismcfg

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/capitalism"
	"github.com/primandproper/primitives-go/v3/capitalism/stripe"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRegisterPaymentManager(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())
		do.ProvideValue(i, &Config{
			Provider: StripeProvider,
			Stripe:   &stripe.Config{APIKey: "sk_test_123"},
		})

		RegisterPaymentManager(i)

		pm, err := do.Invoke[capitalism.PaymentManager](i)
		must.NoError(t, err)
		test.NotNil(t, pm)
	})
}

func TestRegisterWebhookHandler(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())
		do.ProvideValue(i, &Config{
			Provider: StripeProvider,
			Stripe:   &stripe.Config{WebhookSecret: config.Secret(t.Name())},
		})

		RegisterWebhookHandler(i)

		handler, err := do.Invoke[capitalism.WebhookHandler](i)
		must.NoError(t, err)
		test.NotNil(t, handler)
	})
}

func TestRegisterUsageReporter(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())
		do.ProvideValue(i, &Config{
			Provider: StripeProvider,
			Stripe:   &stripe.Config{APIKey: "sk_test_123", WebhookSecret: config.Secret(t.Name())},
		})

		RegisterUsageReporter(i)

		reporter, err := do.Invoke[capitalism.UsageReporter](i)
		must.NoError(t, err)
		test.NotNil(t, reporter)
	})

	T.Run("is registered independently of the payment manager", func(t *testing.T) {
		t.Parallel()

		// The two are wanted by different processes — an API server charges, a
		// worker reports usage — so a deployment registers whichever it runs.
		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())
		do.ProvideValue(i, &Config{Provider: NoopProvider})

		RegisterUsageReporter(i)

		reporter, err := do.Invoke[capitalism.UsageReporter](i)
		must.NoError(t, err)
		test.NotNil(t, reporter)

		_, err = do.Invoke[capitalism.PaymentManager](i)
		test.Error(t, err)
	})
}
