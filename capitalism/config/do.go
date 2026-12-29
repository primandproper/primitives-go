package capitalismcfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/capitalism"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/samber/do/v2"
)

// RegisterPaymentManager registers a capitalism.PaymentManager with the injector.
//
// Webhooks are RegisterWebhookHandler's. The two are separate because a provider may
// serve only one of them.
func RegisterPaymentManager(i do.Injector) {
	do.Provide(i, func(i do.Injector) (capitalism.PaymentManager, error) {
		pillars, err := observability.InvokePillars(i)
		if err != nil {
			return nil, err
		}

		return NewPaymentManager(
			do.MustInvoke[context.Context](i),
			do.MustInvoke[*Config](i),
			WithPillars(pillars),
		)
	})
}

// RegisterWebhookHandler registers a capitalism.WebhookHandler with the injector.
//
// Nothing optional is resolved out of the container alongside it. It used to look
// for a registered stripe.EventHandler, which made acting on a webhook depend on a type from
// the provider subpackage and on a registration whose absence was silent;
// WebhookHandler.HandleEventWebhook now returns the verified capitalism.Event to whoever
// mounted the endpoint.
func RegisterWebhookHandler(i do.Injector) {
	do.Provide(i, func(i do.Injector) (capitalism.WebhookHandler, error) {
		pillars, err := observability.InvokePillars(i)
		if err != nil {
			return nil, err
		}

		return NewWebhookHandler(
			do.MustInvoke[context.Context](i),
			do.MustInvoke[*Config](i),
			WithPillars(pillars),
		)
	})
}

// RegisterUsageReporter registers a capitalism.UsageReporter with the injector.
//
// It is a separate registration from RegisterPaymentManager because the two are
// wanted by different processes: an API server charges, and a worker reports
// usage. A deployment registers whichever of the two it actually runs.
func RegisterUsageReporter(i do.Injector) {
	do.Provide(i, func(i do.Injector) (capitalism.UsageReporter, error) {
		pillars, err := observability.InvokePillars(i)
		if err != nil {
			return nil, err
		}

		return NewUsageReporter(
			do.MustInvoke[context.Context](i),
			do.MustInvoke[*Config](i),
			WithPillars(pillars),
		)
	})
}
