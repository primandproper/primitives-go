package stripe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/capitalism"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/random"
	"github.com/primandproper/primitives-go/v3/webhooks/inbound"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

// stripeAPIVersion is the API version the test events are stamped with.
//
// Nothing in this package reads it: a webhook is rendered in its endpoint's pinned version,
// whatever stripe-go was generated against, so the adapter accepts every version rather than
// refusing the ones that differ from the SDK's. It is set so the fixtures look like what
// Stripe sends.
const stripeAPIVersion = stripe.APIVersion

type errReader struct{}

func (*errReader) Read([]byte) (int, error) { return 0, fmt.Errorf("read error") }
func (*errReader) Close() error             { return nil }

func TestNewPaymentManager(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		pm, err := NewPaymentManager(&Config{})

		must.NoError(t, err)
		test.NotNil(t, pm)
	})

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()

		pm, err := NewPaymentManager(nil)

		test.Error(t, err)
		test.Nil(t, pm)
	})
}

// withWebhookSecret points pm's verifier at secret, standing in for the construction the
// config path does.
func withWebhookSecret(t *testing.T, pm *PaymentManager, secret string) {
	t.Helper()

	verifier, err := inbound.NewStripeVerifier(secret)
	must.NoError(t, err)

	pm.verifier = verifier
}

// signedWebhookRequest builds a request carrying event, signed under secret.
func signedWebhookRequest(t *testing.T, _ *PaymentManager, secret string, event *stripe.Event) *http.Request {
	t.Helper()

	payload, err := json.Marshal(event)
	must.NoError(t, err)

	return signedRawWebhookRequest(t, secret, payload)
}

// signedRawWebhookRequest builds a request carrying payload byte for byte, signed under
// secret.
//
// The header comes from stripe-go's own test helper rather than from this module, which is
// what makes these tests a cross-check: the SDK signs, webhooks/inbound verifies, and the two
// agreeing is the evidence that the scheme extracted onto the seam is the same scheme.
//
// It takes bytes rather than a stripe.Event because a payload re-encoded from the SDK's
// struct can only ever carry the fields that struct knows, and the fields it does not know
// are the ones Stripe adds next.
func signedRawWebhookRequest(t *testing.T, secret string, payload []byte) *http.Request {
	t.Helper()

	ctx := t.Context()

	signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{
		Payload:   payload,
		Secret:    secret,
		Timestamp: time.Now(),
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://whatever.whocares.gov", bytes.NewReader(signed.Payload))
	must.NoError(t, err)
	req.Header.Set(inbound.StripeSignatureHeader, signed.Header)

	return req
}

// newWebhookManager builds a manager whose verifier trusts a freshly generated secret, and
// returns both.
func newWebhookManager(t *testing.T) (pm *PaymentManager, secret string) {
	t.Helper()

	secret, err := random.GenerateHexEncodedString(t.Context(), 32)
	must.NoError(t, err)
	must.NotEq(t, "", secret)

	manager, err := NewPaymentManager(&Config{})
	must.NoError(t, err)

	withWebhookSecret(t, manager, secret)

	return manager, secret
}

// paymentIntentEvent is a payment_intent.succeeded event carrying intent.
func paymentIntentEvent(t *testing.T, id string, intent *stripe.PaymentIntent) *stripe.Event {
	t.Helper()

	raw, err := json.Marshal(intent)
	must.NoError(t, err)

	return &stripe.Event{
		APIVersion: stripeAPIVersion,
		ID:         id,
		Data:       &stripe.EventData{Raw: json.RawMessage(raw)},
		Type:       stripe.EventTypePaymentIntentSucceeded,
	}
}

func Test_stripePaymentManager_HandleEventWebhook(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		req := signedWebhookRequest(t, pm, secret, paymentIntentEvent(t, "evt_123", &stripe.PaymentIntent{
			ID:       "pi_123",
			Amount:   4200,
			Currency: "usd",
		}))

		obs := observability.NewRecordingObserver()
		pm.o11y = obs

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)

		test.EqOp(t, "evt_123", event.ID)
		test.EqOp(t, string(stripe.EventTypePaymentIntentSucceeded), event.Type)
		// A payment intent is not a subscription, and the nil says so rather than
		// reporting a standing nothing in this delivery described.
		test.Nil(t, event.Subscription)

		obs.ObservedOperationWithData(t, map[string]any{
			"stripe.event_id":          "evt_123",
			"stripe.payment_intent_id": "pi_123",
			"stripe.amount":            int64(4200),
			"stripe.currency":          stripe.Currency("usd"),
		})
	})

	T.Run("with no webhook secret configured", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		pm, err := NewPaymentManager(&Config{})
		must.NoError(t, err)

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://whatever.whocares.gov", bytes.NewReader([]byte(`{}`)))
		must.NoError(t, err)

		// Not a signature error: the endpoint is misconfigured, and reporting it as a bad
		// signature would blame Stripe for a missing environment variable.
		event, err := pm.HandleEventWebhook(req)
		test.ErrorIs(t, err, ErrWebhookSecretNotConfigured)
		test.Nil(t, event)
	})

	T.Run("with error reading body", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		pm, _ := newWebhookManager(t)

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://whatever.whocares.gov", http.NoBody)
		must.NoError(t, err)
		must.NotNil(t, req)
		req.Body = &errReader{}

		event, err := pm.HandleEventWebhook(req)
		test.Error(t, err)
		test.Nil(t, event)
	})

	T.Run("with oversized body", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		pm, _ := newWebhookManager(t)

		// A body larger than the cap must be rejected rather than read into memory.
		oversized := bytes.Repeat([]byte("a"), maxWebhookBodyBytes+1)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://whatever.whocares.gov", bytes.NewReader(oversized))
		must.NoError(t, err)
		req.Header.Set(inbound.StripeSignatureHeader, "sig")

		event, err := pm.HandleEventWebhook(req)
		test.Error(t, err)
		test.Nil(t, event)
	})

	T.Run("with invalid signature", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		pm, _ := newWebhookManager(t)

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://whatever.whocares.gov", bytes.NewReader([]byte(`{}`)))
		must.NoError(t, err)
		must.NotNil(t, req)
		req.Header.Set(inbound.StripeSignatureHeader, "invalid_signature")

		event, err := pm.HandleEventWebhook(req)
		test.ErrorIs(t, err, inbound.ErrInvalidSignature)
		test.Nil(t, event)
	})

	T.Run("with a signature minted under a different secret", func(t *testing.T) {
		t.Parallel()

		pm, _ := newWebhookManager(t)

		other, err := random.GenerateHexEncodedString(t.Context(), 32)
		must.NoError(t, err)

		req := signedWebhookRequest(t, pm, other, paymentIntentEvent(t, "evt_123", &stripe.PaymentIntent{}))

		event, err := pm.HandleEventWebhook(req)
		test.ErrorIs(t, err, inbound.ErrInvalidSignature)
		test.Nil(t, event)
	})

	T.Run("with an event that is not JSON", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		// Signed, so it gets past verification and reaches the decoder.
		req := signedRawWebhookRequest(t, secret, []byte(`not json`))

		event, err := pm.HandleEventWebhook(req)
		test.Error(t, err)
		test.Nil(t, event)
	})

	T.Run("with a payment intent that does not decode", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		// The envelope decodes and the nested object does not.
		req := signedRawWebhookRequest(t, secret, []byte(`{"id":"evt_123","type":"payment_intent.succeeded","data":{"object":["not","a","payment","intent"]}}`))

		event, err := pm.HandleEventWebhook(req)
		test.Error(t, err)
		test.Nil(t, event)
	})

	T.Run("with a data object that is explicitly null", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		req := signedRawWebhookRequest(t, secret, []byte(`{"id":"evt_123","type":"account.updated","data":{"object":null}}`))

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)
		test.Nil(t, event.Payload)
	})

	T.Run("with unhandled event type", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		req := signedWebhookRequest(t, pm, secret, &stripe.Event{
			APIVersion: stripeAPIVersion,
			Data:       &stripe.EventData{Raw: json.RawMessage(`{}`)},
			Type:       stripe.EventTypeAccountUpdated,
		})

		obs := observability.NewRecordingObserver()
		pm.o11y = obs

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)

		// An event this package decodes nothing from still comes back: the caller holds a
		// stripe-go of its own for exactly this case, and dropping the payload would leave
		// it nothing to decode.
		test.EqOp(t, string(stripe.EventTypeAccountUpdated), event.Type)
		test.Eq(t, []byte(`{}`), event.Payload)
		test.Nil(t, event.Subscription)

		obs.ObservedOperationWithData(t, map[string]any{
			"event_type": string(stripe.EventTypeAccountUpdated),
		})
	})

	T.Run("with an event carrying no data object", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		// A verified delivery is still whatever its sender chose to send. Nothing here may
		// dereference the data pointer on trust.
		req := signedWebhookRequest(t, pm, secret, &stripe.Event{
			APIVersion: stripeAPIVersion,
			ID:         "evt_123",
			Type:       stripe.EventTypeAccountUpdated,
		})

		event, err := pm.HandleEventWebhook(req)
		test.NoError(t, err)
		must.NotNil(t, event)
		test.Nil(t, event.Payload)
	})
}

// basilSubscriptionEvent is a customer.subscription.updated delivery as an endpoint pinned to
// 2025-03-31.basil or later renders it: the billing period on the item, none at the top level,
// and a top-level context the SDK this package was first written against did not know.
//
// It is a literal rather than a stripe.Event re-encoded, because the fields under test are the
// ones a struct generated from an older spec cannot carry.
const basilSubscriptionEvent = `{
	"id": "evt_1",
	"object": "event",
	"api_version": "2025-04-30.basil",
	"context": "acct_123",
	"created": 1700000000,
	"livemode": false,
	"pending_webhooks": 1,
	"request": {"id": "req_1", "idempotency_key": "k", "new_request_field": 1},
	"type": "customer.subscription.updated",
	"data": {
		"object": {
			"id": "sub_1",
			"object": "subscription",
			"status": "active",
			"customer": "cus_1",
			"brand_new_field": true,
			"items": {"object": "list", "data": [
				{"id": "si_1", "current_period_start": 1700000000, "current_period_end": 1702592000, "price": {"id": "price_1", "product": "prod_1"}}
			]}
		},
		"previous_attributes": {"status": "trialing"},
		"new_data_field": {"nested": [1, 2, 3]}
	}
}`

func TestPaymentManager_HandleEventWebhook_UnknownFields(T *testing.T) {
	T.Parallel()

	T.Run("accepts and maps an event with fields at every level it has never seen", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		event, err := pm.HandleEventWebhook(signedRawWebhookRequest(t, secret, []byte(basilSubscriptionEvent)))
		must.NoError(t, err)
		must.NotNil(t, event)
		must.NotNil(t, event.Subscription)

		test.EqOp(t, "evt_1", event.ID)
		test.EqOp(t, string(stripe.EventTypeCustomerSubscriptionUpdated), event.Type)
		test.EqOp(t, "sub_1", event.Subscription.ID)
		test.EqOp(t, "cus_1", event.Subscription.CustomerID)
		test.EqOp(t, capitalism.SubscriptionStatusActive, event.Subscription.Status)
		test.EqOp(t, "price_1", event.Subscription.PriceID)
		test.EqOp(t, "prod_1", event.Subscription.ProductID)

		must.NotNil(t, event.Subscription.CurrentPeriodStart)
		must.NotNil(t, event.Subscription.CurrentPeriodEnd)
		test.EqOp(t, int64(1700000000), event.Subscription.CurrentPeriodStart.Unix())
		test.EqOp(t, int64(1702592000), event.Subscription.CurrentPeriodEnd.Unix())
	})

	T.Run("accepts an unknown top-level field", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		event, err := pm.HandleEventWebhook(signedRawWebhookRequest(t, secret,
			[]byte(`{"context":"acct_123","id":"evt_1","type":"invoice.paid","data":{"object":{"id":"in_1"}}}`)))
		must.NoError(t, err)
		must.NotNil(t, event)

		test.EqOp(t, "evt_1", event.ID)
		test.EqOp(t, "invoice.paid", event.Type)
		test.Eq(t, []byte(`{"id":"in_1"}`), event.Payload)
	})

	T.Run("accepts an unknown field under request", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		event, err := pm.HandleEventWebhook(signedRawWebhookRequest(t, secret,
			[]byte(`{"id":"evt_2","object":"event","type":"invoice.paid","request":{"id":"req_1","idempotency_key":"k","new_request_field":1},"data":{"object":{"id":"in_1"}}}`)))
		must.NoError(t, err)
		must.NotNil(t, event)

		test.EqOp(t, "evt_2", event.ID)
	})

	T.Run("accepts an unknown field on a payment intent", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		event, err := pm.HandleEventWebhook(signedRawWebhookRequest(t, secret,
			[]byte(`{"id":"evt_3","type":"payment_intent.succeeded","data":{"object":{"id":"pi_1","amount":4200,"currency":"usd","brand_new_field":{"a":1}}}}`)))
		must.NoError(t, err)
		must.NotNil(t, event)

		test.EqOp(t, "evt_3", event.ID)
	})

	T.Run("accepts a known field in a shape the SDK would not decode", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		// The envelope names three fields and nothing else. A property the SDK types one way
		// arriving another — here a request rendered as the bare string pre-2017 API versions
		// sent — is not this package's to refuse.
		event, err := pm.HandleEventWebhook(signedRawWebhookRequest(t, secret,
			[]byte(`{"id":"evt_4","type":"invoice.paid","request":"req_1","created":"yesterday","data":{"object":{"id":"in_1"}}}`)))
		must.NoError(t, err)
		must.NotNil(t, event)

		test.EqOp(t, "evt_4", event.ID)
	})
}

func TestPaymentManager_HandleEventWebhook_BillingPeriod(T *testing.T) {
	T.Parallel()

	start := time.Date(2026, time.September, 1, 12, 0, 0, 0, time.UTC)
	end := time.Date(2026, time.October, 1, 12, 0, 0, 0, time.UTC)

	// handle delivers a customer.subscription.updated event carrying object.
	handle := func(t *testing.T, object string) *capitalism.SubscriptionState {
		t.Helper()

		pm, secret := newWebhookManager(t)

		event, err := pm.HandleEventWebhook(signedRawWebhookRequest(t, secret,
			[]byte(`{"id":"evt_1","type":"customer.subscription.updated","data":{"object":`+object+`}}`)))
		must.NoError(t, err)
		must.NotNil(t, event)
		must.NotNil(t, event.Subscription)

		return event.Subscription
	}

	T.Run("reads the period from the items, as basil and later report it", func(t *testing.T) {
		t.Parallel()

		got := handle(t, fmt.Sprintf(`{"id":"sub_1","status":"active","items":{"object":"list","data":[
			{"id":"si_1","current_period_start":%d,"current_period_end":%d,"price":{"id":"price_base"}},
			{"id":"si_2","current_period_start":%d,"current_period_end":%d,"price":{"id":"price_seats"}}
		]}}`, start.Unix(), end.Unix(), start.Unix(), end.Unix()))

		must.NotNil(t, got.CurrentPeriodStart)
		must.NotNil(t, got.CurrentPeriodEnd)
		test.True(t, start.Equal(*got.CurrentPeriodStart))
		test.True(t, end.Equal(*got.CurrentPeriodEnd))
		test.EqOp(t, time.UTC, got.CurrentPeriodEnd.Location())
	})

	T.Run("reads the period from the top level, as endpoints pinned before basil report it", func(t *testing.T) {
		t.Parallel()

		got := handle(t, fmt.Sprintf(`{"id":"sub_1","status":"active","current_period_start":%d,"current_period_end":%d,
			"items":{"object":"list","data":[{"id":"si_1","price":{"id":"price_base"}}]}}`, start.Unix(), end.Unix()))

		must.NotNil(t, got.CurrentPeriodStart)
		must.NotNil(t, got.CurrentPeriodEnd)
		test.True(t, start.Equal(*got.CurrentPeriodStart))
		test.True(t, end.Equal(*got.CurrentPeriodEnd))
	})

	T.Run("prefers the items to the top level", func(t *testing.T) {
		t.Parallel()

		// Not a shape Stripe sends, since no API version has both. Pinned so that which one
		// wins is a decision rather than an accident of field order.
		got := handle(t, fmt.Sprintf(`{"id":"sub_1","status":"active","current_period_start":1,"current_period_end":2,
			"items":{"object":"list","data":[{"id":"si_1","current_period_start":%d,"current_period_end":%d}]}}`, start.Unix(), end.Unix()))

		must.NotNil(t, got.CurrentPeriodEnd)
		test.True(t, end.Equal(*got.CurrentPeriodEnd))
	})

	T.Run("reports no period when the items disagree", func(t *testing.T) {
		t.Parallel()

		// Two items on different cycles have no single answer to when access lapses, and the
		// first item's is not one. Nor is the top level, which the items have superseded.
		other := end.AddDate(0, 1, 0)
		got := handle(t, fmt.Sprintf(`{"id":"sub_1","status":"active","current_period_start":%d,"current_period_end":%d,
			"items":{"object":"list","data":[
				{"id":"si_1","current_period_start":%d,"current_period_end":%d},
				{"id":"si_2","current_period_start":%d,"current_period_end":%d}
			]}}`, start.Unix(), end.Unix(), start.Unix(), end.Unix(), end.Unix(), other.Unix()))

		test.Nil(t, got.CurrentPeriodStart)
		test.Nil(t, got.CurrentPeriodEnd)
	})

	T.Run("keeps the end the items agree on when only their starts differ", func(t *testing.T) {
		t.Parallel()

		got := handle(t, fmt.Sprintf(`{"id":"sub_1","status":"active","items":{"object":"list","data":[
			{"id":"si_1","current_period_start":%d,"current_period_end":%d},
			{"id":"si_2","current_period_start":%d,"current_period_end":%d}
		]}}`, start.Unix(), end.Unix(), start.AddDate(0, 0, 3).Unix(), end.Unix()))

		test.Nil(t, got.CurrentPeriodStart)
		must.NotNil(t, got.CurrentPeriodEnd)
		test.True(t, end.Equal(*got.CurrentPeriodEnd))
	})

	T.Run("ignores items that report no period", func(t *testing.T) {
		t.Parallel()

		got := handle(t, fmt.Sprintf(`{"id":"sub_1","status":"active","items":{"object":"list","data":[
			null,
			{"id":"si_1"},
			{"id":"si_2","current_period_start":%d,"current_period_end":%d}
		]}}`, start.Unix(), end.Unix()))

		must.NotNil(t, got.CurrentPeriodStart)
		must.NotNil(t, got.CurrentPeriodEnd)
		test.True(t, end.Equal(*got.CurrentPeriodEnd))
	})

	T.Run("reports no period when neither shape carries one", func(t *testing.T) {
		t.Parallel()

		got := handle(t, `{"id":"sub_1","status":"active","items":{"object":"list","data":[{"id":"si_1"}]}}`)

		test.Nil(t, got.CurrentPeriodStart)
		test.Nil(t, got.CurrentPeriodEnd)
	})

	T.Run("errors on a top-level period that is not a timestamp", func(t *testing.T) {
		t.Parallel()

		pm, secret := newWebhookManager(t)

		event, err := pm.HandleEventWebhook(signedRawWebhookRequest(t, secret,
			[]byte(`{"id":"evt_1","type":"customer.subscription.updated","data":{"object":{"id":"sub_1","status":"active","current_period_end":"soon"}}}`)))
		test.Error(t, err)
		test.Nil(t, event)
	})
}
