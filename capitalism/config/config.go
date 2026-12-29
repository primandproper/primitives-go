// Package capitalismcfg builds the payments seam from one configuration — a
// capitalism.PaymentManager, a capitalism.WebhookHandler and a
// capitalism.UsageReporter — over Stripe, RevenueCat, or the noop provider.
//
// The constructors share a validation path, so a deployment cannot build a
// payment manager against a config the usage reporter would have rejected.
// Naming the noop provider is what makes "meter everything, bill nothing" a
// supported deployment; reaching it by leaving Provider unset is not, because a
// manager that accepts every charge and moves no money looks like a working one.
//
// Not every provider serves all three. RevenueCat prices whole subscriptions
// through the mobile stores and has neither a server-side purchase API nor a
// metered usage one, so selecting it builds a webhook handler, refuses a payment
// manager with revenuecat.ErrOutboundUnsupported, and refuses a usage reporter
// with revenuecat.ErrUsageReportingUnsupported — refuses, rather than quietly
// handing back the noop one, because a worker that flushes usage into nothing
// looks exactly like a worker that is billing.
//
// A Stripe config missing the credential for the direction asked for is refused
// at construction too, since what it built could do nothing.
package capitalismcfg

import (
	"context"
	"slices"

	"github.com/primandproper/primitives-go/v3/capitalism"
	"github.com/primandproper/primitives-go/v3/capitalism/noop"
	"github.com/primandproper/primitives-go/v3/capitalism/revenuecat"
	"github.com/primandproper/primitives-go/v3/capitalism/stripe"
	"github.com/primandproper/primitives-go/v3/config/cfgnorm"
	"github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// StripeProvider is the key that indicates Stripe should be used for payments.
	StripeProvider = "stripe"
	// RevenueCatProvider is the key that indicates RevenueCat should be used for
	// payments. It builds only a webhook handler — mobile store purchases are
	// made on the device — and no payment manager or usage reporter.
	RevenueCatProvider = "revenuecat"
	// NoopProvider charges nothing and reports no usage. It must be selected
	// deliberately — an unset or typo'd provider is an error, because a payment
	// manager that silently accepts every call without charging anyone looks like
	// a working deployment right up until someone reconciles the books.
	//
	// It is also what makes "meter everything, bill nothing" a supported
	// deployment: metering keeps counting durably and enforcing quotas, and
	// nothing reaches a provider.
	NoopProvider = "noop"
)

type (
	// Config allows for the configuration of this package and its subpackages.
	Config struct {
		Stripe     *stripe.Config     `env:",init"    envPrefix:"STRIPE_"       json:"stripe,omitempty"     yaml:"stripe,omitempty"`
		RevenueCat *revenuecat.Config `env:",init"    envPrefix:"REVENUECAT_"   json:"revenueCat,omitempty" yaml:"revenueCat,omitempty"`
		Provider   string             `env:"PROVIDER" json:"provider,omitempty" yaml:"provider,omitempty"`
	}
)

// providers are every provider this package implements. Validation and every
// constructor read it.
var providers = []string{StripeProvider, RevenueCatProvider, NoopProvider}

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config struct.
//
// A provider's sub-config is skipped rather than merely unguarded when that
// provider is not the selected one: ozzo validates any non-nil pointer to a
// Validatable once a field's rules have run, and `env:",init"` leaves every
// sub-config non-nil. A validation.When guard alone stops the Required rule and
// nothing else, so a webhook secret was demanded of deployments that charge
// nobody — and, with a second provider, of deployments that charge through the
// other one.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	provider := cfgnorm.Provider(cfg.Provider)

	return validation.ValidateStructWithContext(ctx, cfg,
		validation.Field(&cfg.Provider, validation.Required, validation.By(func(any) error {
			// Checked normalized, matching dispatch: validating the raw string
			// rejected "Stripe" and " stripe " while the constructors built them.
			if !slices.Contains(providers, provider) {
				return errors.Wrapf(errors.ErrUnknownProvider, "payments provider %q", cfg.Provider)
			}

			return nil
		})),
		validation.Field(&cfg.Stripe, validation.Skip.When(provider != StripeProvider), validation.Required),
		validation.Field(&cfg.RevenueCat, validation.Skip.When(provider != RevenueCatProvider), validation.Required),
	)
}

// prepare validates cfg, shared by the constructors so that building a payment
// manager cannot succeed against a config the usage reporter would reject.
//
// It returns the normalized provider, which is what the callers dispatch on.
func prepare(ctx context.Context, cfg *Config) (string, error) {
	if cfg == nil {
		return "", errors.ErrNilInputParameter
	}

	provider, err := cfgnorm.SelectProvider(cfg.Provider, providers, "payments provider")
	if err != nil {
		return "", err
	}

	if err = cfg.ValidateWithContext(ctx); err != nil {
		return "", errors.Wrap(err, "validating payments config")
	}

	return provider, nil
}

// NewPaymentManager provides a capitalism.PaymentManager implementation based on the
// config, for the outbound calls. NewWebhookHandler builds the inbound half.
//
// RevenueCat has no outbound calls, and is refused with revenuecat.ErrOutboundUnsupported.
// Stripe needs an API key to make them, and is refused with stripe.ErrAPIKeyNotConfigured
// without one.
//
// Each provider is built into a variable and returned only once its error is
// known to be nil. The provider constructors return their own concrete types,
// so returning one straight through would convert a nil *stripe.PaymentManager into a
// non-nil capitalism.PaymentManager on the error path, and a caller testing the result against
// nil would find a manager that panics on first use.
func NewPaymentManager(ctx context.Context, cfg *Config, opts ...Option) (capitalism.PaymentManager, error) {
	o := newOptions(opts)

	provider, err := prepare(ctx, cfg)
	if err != nil {
		return nil, err
	}

	switch provider {
	case StripeProvider:
		if cfg.Stripe.APIKey == "" {
			return nil, errors.Wrap(stripe.ErrAPIKeyNotConfigured, "building payment manager")
		}

		m, managerErr := stripe.NewPaymentManager(cfg.Stripe, o.stripeOptions()...)
		if managerErr != nil {
			return nil, managerErr
		}

		return m, nil
	case RevenueCatProvider:
		return nil, errors.Wrap(revenuecat.ErrOutboundUnsupported, "building payment manager")
	case NoopProvider:
		return noop.NewPaymentManager(), nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "payments provider %q", cfg.Provider)
	}
}

// NewWebhookHandler provides a capitalism.WebhookHandler implementation based on the
// config, for the provider's inbound webhooks. NewPaymentManager builds the outbound half.
//
// It takes no event handler. A verified delivery comes back from
// WebhookHandler.HandleEventWebhook as a capitalism.Event, so a consumer acting on webhooks
// names nothing from capitalism/stripe — which is the point of the inbound vocabulary, and
// was not true while the callback had to be typed on the provider subpackage.
//
// Stripe needs a webhook secret to verify a delivery, and is refused with
// stripe.ErrWebhookSecretNotConfigured without one.
//
// Each provider is built into a variable and returned only once its error is known to be
// nil, for the reason NewPaymentManager gives.
func NewWebhookHandler(ctx context.Context, cfg *Config, opts ...Option) (capitalism.WebhookHandler, error) {
	o := newOptions(opts)

	provider, err := prepare(ctx, cfg)
	if err != nil {
		return nil, err
	}

	switch provider {
	case StripeProvider:
		if cfg.Stripe.WebhookSecret == "" {
			return nil, errors.Wrap(stripe.ErrWebhookSecretNotConfigured, "building webhook handler")
		}

		h, handlerErr := stripe.NewPaymentManager(cfg.Stripe, o.stripeOptions()...)
		if handlerErr != nil {
			return nil, handlerErr
		}

		return h, nil
	case RevenueCatProvider:
		h, handlerErr := revenuecat.NewWebhookHandler(cfg.RevenueCat, revenuecat.WithLogger(o.logger), revenuecat.WithTracerProvider(o.tracerProvider), revenuecat.WithMetricsProvider(o.metricsProvider))
		if handlerErr != nil {
			return nil, handlerErr
		}

		return h, nil
	case NoopProvider:
		return noop.NewPaymentManager(), nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "payments provider %q", cfg.Provider)
	}
}

// NewUsageReporter provides a capitalism.UsageReporter based on the config.
//
// Each provider is built into a variable and returned only once its error is
// known to be nil. The provider constructors return their own concrete types,
// so returning one straight through would convert a nil *stripe.UsageReporter into a
// non-nil capitalism.UsageReporter on the error path, and a caller testing the result against
// nil would find a reporter that panics on first use.
func NewUsageReporter(ctx context.Context, cfg *Config, opts ...Option) (capitalism.UsageReporter, error) {
	o := newOptions(opts)

	provider, err := prepare(ctx, cfg)
	if err != nil {
		return nil, err
	}

	switch provider {
	case StripeProvider:
		r, reporterErr := stripe.NewUsageReporter(cfg.Stripe, o.stripeOptions()...)
		if reporterErr != nil {
			return nil, reporterErr
		}

		return r, nil
	case RevenueCatProvider:
		// Refused rather than answered with the noop reporter. RevenueCat prices
		// whole subscriptions and has no meter to post to, and a flush loop
		// reporting into a reporter that discards everything is indistinguishable
		// from one that is billing — right up until somebody reconciles the books.
		//
		// Under the provider's own usage sentinel rather than the one
		// NewPaymentManager reports: that refuses because the store owns the
		// purchase, and this refuses because the model does not meter. A caller
		// matching on either gets the message that describes what it asked for.
		return nil, errors.Wrap(revenuecat.ErrUsageReportingUnsupported, "reporting usage")
	case NoopProvider:
		return noop.NewUsageReporter(), nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "payments provider %q", cfg.Provider)
	}
}
