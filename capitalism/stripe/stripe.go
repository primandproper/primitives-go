package stripe

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/capitalism"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/webhooks/inbound"

	"github.com/stripe/stripe-go/v87"
)

const (
	implementationName = "stripe_payment_manager"
	// subscriptionEventPrefix is the prefix every Stripe event whose data object is a
	// Subscription shares — created, updated, deleted, paused, resumed, trial_will_end and
	// the pending-update pair. Matching the prefix rather than listing the eight is what
	// keeps a subscription event Stripe adds later from arriving with its status undecoded.
	subscriptionEventPrefix = "customer.subscription."
	// maxWebhookBodyBytes bounds how much of a webhook request body we read; Stripe
	// event payloads are well under this, and it stops a hostile client from forcing
	// an unbounded allocation on this public endpoint.
	maxWebhookBodyBytes = 64 << 10 // 64 KiB
)

var (
	_ capitalism.PaymentManager = (*PaymentManager)(nil)
	_ capitalism.WebhookHandler = (*PaymentManager)(nil)

	// ErrNilConfig indicates a nil config was provided.
	ErrNilConfig = platformerrors.New("stripe config is nil")
	// ErrAPIKeyNotConfigured indicates an outbound operation was attempted without a Stripe API
	// key. The webhook path needs only WebhookSecret, so the key is optional at construction;
	// outbound operations require it.
	ErrAPIKeyNotConfigured = platformerrors.New("stripe API key not configured; set the API key to use outbound operations")

	// ErrWebhookSecretNotConfigured indicates an inbound webhook arrived at a manager built
	// without one. The outbound operations need only APIKey, so the secret is optional at
	// construction; the webhook path requires it.
	//
	// It is its own error because the alternative — verifying under an empty secret — rejects
	// every delivery with a signature error, which reads as Stripe's fault rather than as a
	// missing environment variable.
	ErrWebhookSecretNotConfigured = platformerrors.New("stripe webhook secret not configured; set the webhook secret to receive events")
)

type (
	// PaymentManager is the Stripe implementation of both capitalism.PaymentManager
	// and capitalism.WebhookHandler. It is exported, and returned by NewPaymentManager, so a caller who has chosen
	// Stripe can depend on that choice rather than on the interface every payment
	// processor shares.
	PaymentManager struct {
		o11y        observability.Observer
		client      *stripe.Client
		instruments *instruments
		verifier    inbound.Verifier
	}

	// webhookEnvelope is the part of a Stripe event this package reads.
	//
	// It is deliberately not stripe.Event. Stripe adds properties to the event object as a
	// backward-compatible change — `context` arrived in 2025-04-30.basil — and the SDK's
	// struct only knows the ones that existed when it was generated, so any decoder strict
	// enough to care turns each addition into every delivery failing. Naming only the three
	// fields this package acts on means an envelope Stripe extends tomorrow decodes as the
	// one it sends today; everything else stays in the payload, undecoded, for a caller
	// that wants it.
	webhookEnvelope struct {
		Data *struct {
			Object json.RawMessage `json:"object"`
		} `json:"data"`
		ID   string `json:"id"`
		Type string `json:"type"`
	}

	// subscriptionPeriod is where API versions before 2025-03-31.basil put a
	// subscription's billing period: at the top level of the subscription.
	//
	// stripe-go dropped the fields when Stripe moved them onto the subscription's items,
	// but a webhook is rendered in the API version its endpoint is pinned to rather than
	// the one the SDK was generated for, so an endpoint created before basil still sends
	// them here and nowhere else. They are read from the raw object, beside the SDK's
	// decode rather than through it.
	subscriptionPeriod struct {
		CurrentPeriodStart int64 `json:"current_period_start"`
		CurrentPeriodEnd   int64 `json:"current_period_end"`
	}
)

// NewPaymentManager builds a Stripe-backed PaymentManager. When cfg.APIKey is set, an API
// client is initialized for outbound operations, calling through the client WithHTTPClient
// names; when cfg.WebhookSecret is set, a verifier is built for the inbound webhook path.
// Either half works without the other.
//
// It takes no event handler. HandleEventWebhook returns the verified delivery as a
// capitalism.Event, so acting on a webhook is something the caller does with a return value
// on the request's own goroutine, rather than something it registers here — which is what
// forced a consumer that never otherwise names Stripe to import this package for a callback
// signature.
func NewPaymentManager(cfg *Config, opts ...Option) (*PaymentManager, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}

	o := newOptions(opts)

	instruments, err := newInstruments(o.metricsProvider)
	if err != nil {
		return nil, err
	}

	m := &PaymentManager{
		o11y:        observability.NewObserver(implementationName, o.logger, o.tracerProvider),
		instruments: instruments,
	}

	if cfg.APIKey != "" {
		m.client = newAPIClient(cfg.APIKey.Reveal(), o.httpClient, o.logger)
	}

	if cfg.WebhookSecret != "" {
		verifier, verifierErr := inbound.NewStripeVerifier(cfg.WebhookSecret.Reveal())
		if verifierErr != nil {
			return nil, platformerrors.Wrap(verifierErr, "building the stripe webhook verifier")
		}

		m.verifier = verifier
	}

	return m, nil
}

// HandleEventWebhook verifies an inbound Stripe delivery and returns what it says, in this
// module's own vocabulary.
//
// Verification runs through webhooks/inbound's Stripe scheme rather than through stripe-go's,
// so this module has one implementation of the t=…,v1=… format — the same one a service that
// receives Stripe webhooks without a PaymentManager gets from inbound.NewStripeVerifier.
//
// A delivery about a subscription comes back with its Subscription populated, its status
// mapped through this package's table, so the caller reconciling an account's standing does
// not decode Stripe JSON to find out what changed. Everything else comes back with the raw
// payload and nothing decoded, which is all this package can honestly say about it.
//
// This does the work inline, on the request's goroutine, and so couples Stripe's ack deadline
// to how long the caller takes with what it returns. A service whose handling does anything
// slow should mount an inbound.Receiver instead, which publishes the delivery and acks; this
// path exists for handling that is genuinely fast.
func (s *PaymentManager) HandleEventWebhook(req *http.Request) (_ *capitalism.Event, err error) {
	ctx, op := s.o11y.Begin(req.Context())
	defer op.End()

	startedAt := time.Now()
	defer func() { s.instruments.record(ctx, opHandleWebhook, startedAt, err) }()

	if s.verifier == nil {
		return nil, op.Error(ErrWebhookSecretNotConfigured, "verifying webhook signature")
	}

	// Cap the body of this public, unauthenticated endpoint so a hostile client
	// can't exhaust memory with an arbitrarily large payload.
	payload, err := io.ReadAll(http.MaxBytesReader(nil, req.Body, maxWebhookBodyBytes))
	if err != nil {
		return nil, op.Error(err, "reading webhook body")
	}

	if err = s.verifier.Verify(ctx, req.Header, payload); err != nil {
		return nil, op.Error(err, "verifying webhook signature")
	}

	// Decoded only after verification, so nothing here ever parses bytes Stripe did not send.
	//
	// Through encoding/json rather than this module's encoding package, whose decoder rejects
	// unknown fields. That is the right default for a request this module's own clients
	// shape, and the wrong one for a payload a vendor extends at will: Stripe documents new
	// properties as backward-compatible and tells integrations to ignore unfamiliar fields,
	// and a strict decode here made one new envelope field reject every delivery until Stripe
	// stopped retrying and disabled the endpoint. The data objects below decode the same way.
	var event webhookEnvelope
	if err = json.Unmarshal(payload, &event); err != nil {
		return nil, op.Error(err, "decoding webhook event")
	}

	op.Set("stripe.event_id", event.ID).Set("stripe.event_type", event.Type)

	// Every Stripe event carries a data object, but this is a public endpoint: a delivery
	// signed under the right secret can still be shaped however its sender liked, and
	// dereferencing on trust would turn that into a panic. An explicit null is no more an
	// object than an absent one.
	var raw []byte
	if event.Data != nil && len(event.Data.Object) > 0 && !bytes.Equal(event.Data.Object, []byte("null")) {
		raw = event.Data.Object
	}

	out := &capitalism.Event{ID: event.ID, Type: event.Type, Payload: raw}

	switch {
	case event.Type == string(stripe.EventTypePaymentIntentSucceeded):
		var paymentIntent stripe.PaymentIntent
		if err = json.Unmarshal(raw, &paymentIntent); err != nil {
			return nil, op.Error(err, "decoding payment intent")
		}

		op.Set("stripe.payment_intent_id", paymentIntent.ID).
			Set("stripe.amount", paymentIntent.Amount).
			Set("stripe.currency", paymentIntent.Currency)
	case strings.HasPrefix(event.Type, subscriptionEventPrefix):
		// Every customer.subscription.* event's data object is a Subscription, including
		// the deleted one — Stripe reports a cancellation as a final state on the object
		// rather than as an absence.
		var subscription stripe.Subscription
		if err = json.Unmarshal(raw, &subscription); err != nil {
			return nil, op.Error(err, "decoding subscription")
		}

		// A second pass over the same bytes for the period an older API version put at the
		// top level. It cannot be one decode: stripe.Subscription has its own unmarshaller,
		// and a struct embedding it would hand the whole object to that and fill nothing else.
		var topLevel subscriptionPeriod
		if err = json.Unmarshal(raw, &topLevel); err != nil {
			return nil, op.Error(err, "decoding subscription period")
		}

		out.Subscription = subscriptionState(&subscription, topLevel)

		op.Set("stripe.subscription_id", out.Subscription.ID).
			Set("stripe.customer_id", out.Subscription.CustomerID).
			Set("stripe.subscription_status", out.Subscription.ProviderStatus).
			Set("stripe.price_id", out.Subscription.PriceID).
			Set("stripe.product_id", out.Subscription.ProductID).
			Set("capitalism.subscription_status", out.Subscription.Status.String())

		if out.Subscription.CurrentPeriodEnd != nil {
			// The entitlement boundary, which is what a support question about an account
			// cut off too early or too late is actually asking after.
			op.Set("capitalism.current_period_end", out.Subscription.CurrentPeriodEnd.Format(time.RFC3339))
		}

		if !out.Subscription.Status.Known() {
			// Logged rather than errored: the delivery is genuine and the caller is
			// handed the raw status, so refusing it would drop an event Stripe will
			// not send again. What it needs is an entry in the mapping table, and this
			// is the line that says which one.
			op.Logger().WithValue("stripe.subscription_status", out.Subscription.ProviderStatus).
				Info("unrecognized subscription status")
		}
	default:
		op.Set("event_type", event.Type)
		op.Logger().WithRequest(req).Info("Unhandled event type")
	}

	return out, nil
}

// subscriptionState projects a decoded Stripe subscription onto this module's vocabulary.
//
// Customer is read through its pointer because stripe-go leaves it nil for a payload that
// named no customer, and because the field arrives as either an ID string or an expanded
// object depending on how the endpoint is configured — stripe-go's own unmarshaller absorbs
// that difference, which is the reason this decodes through the SDK's type rather than
// through a hand-rolled struct.
//
// topLevel is the billing period as an endpoint pinned before 2025-03-31.basil reports it,
// and is read only when the items report none; see subscriptionBillingPeriod.
func subscriptionState(subscription *stripe.Subscription, topLevel subscriptionPeriod) *capitalism.SubscriptionState {
	start, end := subscriptionBillingPeriod(subscription.Items, topLevel)

	state := &capitalism.SubscriptionState{
		ID:                 subscription.ID,
		ProviderStatus:     string(subscription.Status),
		CurrentPeriodStart: epochSeconds(start),
		CurrentPeriodEnd:   epochSeconds(end),
	}

	state.Status, _ = MapSubscriptionStatus(string(subscription.Status))

	if subscription.Customer != nil {
		state.CustomerID = subscription.Customer.ID
	}

	state.PriceID, state.ProductID = subscriptionPlacement(subscription.Items)

	return state
}

// subscriptionPlacement is the price and product a subscription's items agree on.
//
// Each is reported only when every item that names one names the same one, and is empty
// otherwise: a subscription with a base price and a metered add-on has two prices and no
// single answer to "which price", and the first of them is not that answer. Two prices of
// one product still agree on the product, which is the case that makes the fields worth
// keeping separate. Every pointer on the way down is checked, because stripe-go leaves
// each of them nil for a payload that omitted the level, and this is a public endpoint.
func subscriptionPlacement(items *stripe.SubscriptionItemList) (priceID, productID string) {
	if items == nil {
		return "", ""
	}

	var prices, products []string
	for _, item := range items.Data {
		if item == nil || item.Price == nil {
			continue
		}

		prices = append(prices, item.Price.ID)

		if item.Price.Product != nil {
			products = append(products, item.Price.Product.ID)
		}
	}

	return agreed(prices), agreed(products)
}

// subscriptionBillingPeriod is the period a subscription is paid through, wherever the
// endpoint's API version put it.
//
// From 2025-03-31.basil Stripe reports the period on each subscription item rather than on
// the subscription, and a webhook is rendered in the endpoint's pinned version, so both
// shapes arrive at once from a deployment with endpoints on either side of the change. The
// items are read first, under the rule subscriptionPlacement uses: each end is reported
// only when every item that names one names the same one, because items billed on different
// cycles have no single answer to "when does access lapse", and the first item's is not that
// answer. Only when no item reports a period at all is the top level read; items that
// disagree have reported one, and falling back past them would answer with a value from a
// shape the payload is not in.
func subscriptionBillingPeriod(items *stripe.SubscriptionItemList, topLevel subscriptionPeriod) (start, end int64) {
	var starts, ends []int64
	if items != nil {
		for _, item := range items.Data {
			if item == nil {
				continue
			}

			if item.CurrentPeriodStart != 0 {
				starts = append(starts, item.CurrentPeriodStart)
			}

			if item.CurrentPeriodEnd != 0 {
				ends = append(ends, item.CurrentPeriodEnd)
			}
		}
	}

	if len(starts) == 0 && len(ends) == 0 {
		return topLevel.CurrentPeriodStart, topLevel.CurrentPeriodEnd
	}

	return agreed(starts), agreed(ends)
}

// agreed is the one non-zero value every entry shares, or zero when there is none or more
// than one.
func agreed[T comparable](values []T) T {
	var out, zero T
	for _, value := range values {
		switch {
		case value == zero:
			continue
		case out == zero:
			out = value
		case out != value:
			return zero
		}
	}

	return out
}

// epochSeconds renders one of Stripe's Unix timestamps as a UTC time, or nil where the
// payload carried none.
//
// stripe-go decodes these as a plain int64 rather than a pointer, so a field the delivery
// omitted and a field it sent as zero arrive here identically — and zero is not a timestamp
// Stripe reports, it is what an absent one decodes to. Passing it through would hand a
// consumer a period that ended in 1970, which is the value that revokes access.
func epochSeconds(seconds int64) *time.Time {
	if seconds == 0 {
		return nil
	}

	at := time.Unix(seconds, 0).UTC()

	return &at
}

// CreateCustomer creates a Stripe customer.
func (s *PaymentManager) CreateCustomer(ctx context.Context, input *capitalism.CustomerCreationInput) (_ *capitalism.Customer, err error) {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	startedAt := time.Now()
	defer func() { s.instruments.record(ctx, opCreateCustomer, startedAt, err) }()

	if input == nil {
		return nil, op.Error(platformerrors.ErrNilInputParameter, "creating customer")
	}
	if s.client == nil {
		return nil, op.Error(ErrAPIKeyNotConfigured, "creating customer")
	}

	params := &stripe.CustomerCreateParams{Metadata: input.Metadata}
	if input.Email != "" {
		params.Email = new(input.Email)
	}
	if input.Name != "" {
		params.Name = new(input.Name)
	}
	applyRequestParams(&params.Params, input.IdempotencyKey)

	customer, err := s.client.V1Customers.Create(ctx, params)
	if err != nil {
		return nil, op.Error(err, "creating customer")
	}

	op.Set("stripe.customer_id", customer.ID)

	return &capitalism.Customer{ID: customer.ID}, nil
}

// CreatePaymentIntent creates a Stripe payment intent.
func (s *PaymentManager) CreatePaymentIntent(ctx context.Context, input *capitalism.PaymentIntentCreationInput) (_ *capitalism.PaymentIntent, err error) {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	startedAt := time.Now()
	defer func() { s.instruments.record(ctx, opCreatePaymentIntent, startedAt, err) }()

	if input == nil {
		return nil, op.Error(platformerrors.ErrNilInputParameter, "creating payment intent")
	}
	if s.client == nil {
		return nil, op.Error(ErrAPIKeyNotConfigured, "creating payment intent")
	}

	params := &stripe.PaymentIntentCreateParams{
		Amount:   new(input.Amount),
		Currency: new(input.Currency),
		Metadata: input.Metadata,
	}
	if input.CustomerID != "" {
		params.Customer = new(input.CustomerID)
	}
	if input.Description != "" {
		params.Description = new(input.Description)
	}
	applyRequestParams(&params.Params, input.IdempotencyKey)

	intent, err := s.client.V1PaymentIntents.Create(ctx, params)
	if err != nil {
		return nil, op.Error(err, "creating payment intent")
	}

	op.Set("stripe.payment_intent_id", intent.ID)

	return &capitalism.PaymentIntent{ID: intent.ID, ClientSecret: intent.ClientSecret}, nil
}

// clientSecretExpansion is the path to the first invoice's client secret, which Stripe
// leaves out of a subscription unless the request asks for it.
const clientSecretExpansion = "latest_invoice.confirmation_secret"

// paymentBehaviorDefaultIncomplete creates a subscription without attempting its first
// payment. stripe-go declares no constant for it.
const paymentBehaviorDefaultIncomplete = "default_incomplete"

// CreateSubscription creates a Stripe subscription for a customer on a single price.
//
// By default the request leaves payment_behavior at Stripe's own default, allow_incomplete:
// Stripe tries to collect the first invoice at once, and a payment that fails or needs the
// customer to authenticate leaves the subscription incomplete, with the ClientSecret to
// finish it. Stripe may instead reject the request when the customer has no payment method.
//
// input.DeferPayment sends default_incomplete, which attempts no payment, so it needs no
// payment method up front. It also has Stripe save the one the customer then pays with as
// the subscription's default, which Stripe otherwise does not do. Stripe expires a
// subscription still unpaid after 23 hours.
func (s *PaymentManager) CreateSubscription(ctx context.Context, input *capitalism.SubscriptionCreationInput) (_ *capitalism.Subscription, err error) {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	startedAt := time.Now()
	defer func() { s.instruments.record(ctx, opCreateSubscription, startedAt, err) }()

	if input == nil {
		return nil, op.Error(platformerrors.ErrNilInputParameter, "creating subscription")
	}
	if s.client == nil {
		return nil, op.Error(ErrAPIKeyNotConfigured, "creating subscription")
	}

	params := &stripe.SubscriptionCreateParams{
		Customer: new(input.CustomerID),
		Items: []*stripe.SubscriptionCreateItemParams{
			{Price: new(input.PriceID)},
		},
		Metadata: input.Metadata,
	}
	if input.DeferPayment {
		params.PaymentBehavior = new(paymentBehaviorDefaultIncomplete)
		params.PaymentSettings = &stripe.SubscriptionCreatePaymentSettingsParams{
			SaveDefaultPaymentMethod: new(string(stripe.SubscriptionPaymentSettingsSaveDefaultPaymentMethodOnSubscription)),
		}
	}
	params.AddExpand(clientSecretExpansion)
	applyRequestParams(&params.Params, input.IdempotencyKey)

	subscription, err := s.client.V1Subscriptions.Create(ctx, params)
	if err != nil {
		return nil, op.Error(err, "creating subscription")
	}

	return observeSubscription(op, subscription), nil
}

// CancelSubscription cancels a Stripe subscription, immediately or at the end of the period
// it is paid through.
//
// An immediate cancellation neither prorates nor refunds the unused time: both are Stripe's
// defaults, and this sends neither parameter.
func (s *PaymentManager) CancelSubscription(ctx context.Context, subscriptionID string, opts *capitalism.SubscriptionCancellationOptions) (_ *capitalism.Subscription, err error) {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	startedAt := time.Now()
	defer func() { s.instruments.record(ctx, opCancelSubscription, startedAt, err) }()

	if subscriptionID == "" {
		return nil, op.Error(platformerrors.ErrEmptyInputParameter, "canceling subscription")
	}
	if s.client == nil {
		return nil, op.Error(ErrAPIKeyNotConfigured, "canceling subscription")
	}

	atPeriodEnd := opts != nil && opts.AtPeriodEnd

	op.Set("stripe.subscription_id", subscriptionID).Set("stripe.cancel_at_period_end", atPeriodEnd)

	// Stripe has no cancel call for the end of the period; it is a flag on the subscription.
	var subscription *stripe.Subscription
	if atPeriodEnd {
		subscription, err = s.client.V1Subscriptions.Update(ctx, subscriptionID, &stripe.SubscriptionUpdateParams{CancelAtPeriodEnd: new(true)})
	} else {
		subscription, err = s.client.V1Subscriptions.Cancel(ctx, subscriptionID, nil)
	}
	if err != nil {
		return nil, op.Error(err, "canceling subscription")
	}

	return observeSubscription(op, subscription), nil
}

// observeSubscription projects a subscription Stripe's API answered with onto
// capitalism.Subscription, recording on op everything but the client secret.
//
// The period is read from the items alone: unlike a webhook, a response is rendered in the
// API version stripe-go pins, which has no top-level one.
func observeSubscription(op observability.Operation, subscription *stripe.Subscription) *capitalism.Subscription {
	state := subscriptionState(subscription, subscriptionPeriod{})

	op.Set("stripe.subscription_id", state.ID).
		Set("stripe.subscription_status", state.ProviderStatus).
		Set("capitalism.subscription_status", state.Status.String())

	out := &capitalism.Subscription{
		ID:                 state.ID,
		Status:             state.Status,
		ProviderStatus:     state.ProviderStatus,
		CurrentPeriodStart: state.CurrentPeriodStart,
		CurrentPeriodEnd:   state.CurrentPeriodEnd,
	}

	if invoice := subscription.LatestInvoice; invoice != nil && invoice.ConfirmationSecret != nil {
		out.ClientSecret = invoice.ConfirmationSecret.ClientSecret
	}

	return out
}

// applyRequestParams attaches an idempotency key, when provided, to a Stripe request so a
// create is safely retryable. The context is not set here: stripe-go's client takes it as
// each call's first argument and writes it onto the params itself.
func applyRequestParams(p *stripe.Params, idempotencyKey string) {
	if idempotencyKey != "" {
		p.SetIdempotencyKey(idempotencyKey)
	}
}
