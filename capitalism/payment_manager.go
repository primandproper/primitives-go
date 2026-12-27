package capitalism

import (
	"context"
	"net/http"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

// ErrPaymentsDisabled is returned by the noop PaymentManager from every
// operation that would otherwise move money or create provider-side state.
//
// It exists because the alternative — returning a zero value and a nil error —
// hands the caller an empty customer or subscription that it will happily
// persist, so the first sign of trouble is a customer record pointing at
// nothing. A deployment that genuinely wants no billing gets that by not
// calling these methods, not by having them lie.
var ErrPaymentsDisabled = platformerrors.New("payments are disabled")

type (
	// WebhookHandler receives a payment provider's webhooks.
	//
	// It is separate from PaymentManager because the two directions are not
	// always both there: RevenueCat sends webhooks and has no server-side
	// purchase API to call. A provider with both, such as Stripe, implements both
	// interfaces on one type.
	WebhookHandler interface {
		// HandleEventWebhook verifies an inbound provider webhook (e.g. Stripe events) and
		// returns what it says, in this module's vocabulary.
		//
		// It returns the event rather than only an error because the alternative made the
		// verified delivery observable in exactly one place — a callback handed to the
		// adapter's constructor — so a consumer that wanted to act on a webhook had to wire
		// its handler through the provider subpackage it otherwise never named.
		//
		// A nil event with a nil error means the delivery was accepted and there is nothing
		// to act on. The noop manager returns it: no provider exists to have sent an event,
		// and inventing one would be the empty-value lie ErrPaymentsDisabled exists to stop.
		HandleEventWebhook(req *http.Request) (*Event, error)
	}

	// PaymentManager makes the outbound calls to a payment provider: the ones that
	// create, charge and cancel. Its inbound counterpart is WebhookHandler.
	PaymentManager interface {
		// CreateCustomer creates a customer with the provider.
		CreateCustomer(ctx context.Context, input *CustomerCreationInput) (*Customer, error)
		// CreatePaymentIntent creates a payment intent (a single charge in progress) and returns it.
		CreatePaymentIntent(ctx context.Context, input *PaymentIntentCreationInput) (*PaymentIntent, error)
		// CreateSubscription subscribes a customer to a price/plan.
		//
		// A nil error means the subscription exists, not that it is paid for. Check the
		// returned Status before granting anything: a SubscriptionStatusIncomplete one is
		// waiting on a first payment, which ClientSecret lets a client SDK complete.
		CreateSubscription(ctx context.Context, input *SubscriptionCreationInput) (*Subscription, error)
		// CancelSubscription ends the subscription with the given provider-assigned ID, and
		// returns it as the cancellation left it. Nil opts cancels immediately.
		//
		// A subscription canceled at period end keeps the status it had until then, so the
		// result reads as still active; CurrentPeriodEnd is when it stops. The provider
		// reports the actual end by webhook.
		CancelSubscription(ctx context.Context, subscriptionID string, opts *SubscriptionCancellationOptions) (*Subscription, error)
	}

	// CustomerCreationInput describes a customer to create. All fields are optional except where a
	// provider requires them; IdempotencyKey, when set, makes the create safely retryable.
	CustomerCreationInput struct {
		Metadata       map[string]string
		Email          string
		Name           string
		IdempotencyKey string
	}

	// Customer is the result of creating a customer.
	Customer struct {
		// ID is the provider-assigned customer ID.
		ID string
	}

	// PaymentIntentCreationInput describes a payment to initiate. Amount is in the smallest unit of
	// Currency (e.g. cents for USD). IdempotencyKey, when set, makes the create safely retryable.
	PaymentIntentCreationInput struct {
		Metadata       map[string]string
		Currency       string
		CustomerID     string
		Description    string
		IdempotencyKey string
		Amount         int64
	}

	// PaymentIntent is the result of creating a payment intent. ClientSecret is handed to a client
	// SDK to complete the payment.
	PaymentIntent struct {
		ID           string
		ClientSecret string
	}

	// SubscriptionCreationInput describes a subscription to create: a customer subscribed to a
	// single price. IdempotencyKey, when set, makes the create safely retryable.
	SubscriptionCreationInput struct {
		Metadata       map[string]string
		CustomerID     string
		PriceID        string
		IdempotencyKey string

		// DeferPayment creates the subscription without trying to collect its first
		// payment, for a customer who has no saved payment method yet. When a payment is
		// due, the subscription is SubscriptionStatusIncomplete until a client SDK
		// completes that payment with the returned ClientSecret, and the payment method
		// used then is kept for renewals.
		//
		// Nothing is charged until the client does so, even if the customer has a saved
		// payment method. False leaves collecting the first payment to the provider's
		// default, which may be an error when there is no payment method to charge.
		DeferPayment bool
	}

	// Subscription is a subscription as an outbound call left it. What a webhook
	// says about one is a SubscriptionState.
	Subscription struct {
		// CurrentPeriodStart and CurrentPeriodEnd bound the current billing period, in
		// UTC. Each is nil where the provider reported no single boundary; see
		// SubscriptionState.
		CurrentPeriodStart *time.Time
		CurrentPeriodEnd   *time.Time

		// ID is the provider-assigned subscription ID.
		ID string

		// Status is the provider's reported status, mapped onto this module's
		// vocabulary. It is SubscriptionStatusUnknown when the adapter did not recognize
		// what the provider reported, which ProviderStatus then carries.
		Status SubscriptionStatus

		// ProviderStatus is the status exactly as the provider spelled it.
		ProviderStatus string

		// ClientSecret is handed to a client SDK to complete the first invoice's payment.
		// It is empty when there is no payment to complete, and always empty from
		// CancelSubscription. It lets its holder complete the payment, so it does not
		// belong in a log or a URL.
		ClientSecret string
	}

	// SubscriptionCancellationOptions says how a subscription ends. The zero value
	// ends it immediately.
	SubscriptionCancellationOptions struct {
		// AtPeriodEnd leaves the subscription running until the end of the period already
		// paid for, and ends it instead of renewing.
		AtPeriodEnd bool
	}
)
