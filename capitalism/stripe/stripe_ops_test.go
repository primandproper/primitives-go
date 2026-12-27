package stripe

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/capitalism"
	"github.com/primandproper/primitives-go/v3/config"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"
	"github.com/primandproper/primitives-go/v3/random"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/stripe/stripe-go/v87"
)

type capturedRequest struct {
	form           url.Values
	method         string
	path           string
	idempotencyKey string
}

// newTestManager builds a stripePaymentManager whose Stripe client talks to an httptest server, so
// a test can drive the outbound operations and inspect the request Stripe would have sent. respond
// returns the (status, JSON body) for a given request path.
func newTestManager(t *testing.T, respond func(path string) (int, string)) (*PaymentManager, *[]capturedRequest) {
	t.Helper()

	var (
		mu       sync.Mutex
		captured []capturedRequest
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		captured = append(captured, capturedRequest{
			method:         r.Method,
			path:           r.URL.Path,
			form:           r.Form,
			idempotencyKey: r.Header.Get("Idempotency-Key"),
		})
		mu.Unlock()

		status, body := respond(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(ts.Close)

	instruments, err := newInstruments(metricsnoop.NewMetricsProvider())
	must.NoError(t, err)

	pm := &PaymentManager{
		client:      newTestAPIClient(ts.URL),
		o11y:        observability.NewObserver(implementationName, loggingnoop.NewLogger(), tracingnoop.NewTracerProvider()),
		instruments: instruments,
	}

	return pm, &captured
}

// newTestAPIClient is a stripe-go client that sends every request to baseURL and logs nothing.
func newTestAPIClient(baseURL string) *stripe.Client {
	return stripe.NewClient("sk_test_123", stripe.WithBackends(stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		URL:           new(baseURL),
		LeveledLogger: &stripe.LeveledLogger{Level: stripe.LevelNull},
	})))
}

func TestStripePaymentManager_CreatePaymentIntent(T *testing.T) {
	T.Parallel()

	T.Run("sends the correct request", func(t *testing.T) {
		t.Parallel()

		pm, captured := newTestManager(t, func(string) (int, string) {
			return http.StatusOK, `{"id":"pi_test","client_secret":"cs_test","object":"payment_intent"}`
		})

		result, err := pm.CreatePaymentIntent(t.Context(), &capitalism.PaymentIntentCreationInput{
			Amount:         1000,
			Currency:       "usd",
			CustomerID:     "cus_abc",
			Description:    "a widget",
			Metadata:       map[string]string{"order_id": "o-42"},
			IdempotencyKey: "idem-pi-1",
		})
		must.NoError(t, err)

		test.EqOp(t, "pi_test", result.ID)
		test.EqOp(t, "cs_test", result.ClientSecret)

		reqs := *captured
		must.SliceLen(t, 1, reqs)
		got := reqs[0]
		test.EqOp(t, http.MethodPost, got.method)
		test.EqOp(t, "/v1/payment_intents", got.path)
		test.EqOp(t, "1000", got.form.Get("amount"))
		test.EqOp(t, "usd", got.form.Get("currency"))
		test.EqOp(t, "cus_abc", got.form.Get("customer"))
		test.EqOp(t, "a widget", got.form.Get("description"))
		test.EqOp(t, "o-42", got.form.Get("metadata[order_id]"))
		test.EqOp(t, "idem-pi-1", got.idempotencyKey)
	})

	T.Run("errors without an API key", func(t *testing.T) {
		t.Parallel()

		pm, err := NewPaymentManager(&Config{WebhookSecret: "whsec"})
		must.NoError(t, err)

		result, err := pm.CreatePaymentIntent(t.Context(), &capitalism.PaymentIntentCreationInput{Amount: 1, Currency: "usd"})
		test.Error(t, err)
		test.Nil(t, result)
	})

	T.Run("errors on nil input", func(t *testing.T) {
		t.Parallel()

		pm, _ := newTestManager(t, func(string) (int, string) { return http.StatusOK, `{}` })

		result, err := pm.CreatePaymentIntent(t.Context(), nil)
		test.Error(t, err)
		test.Nil(t, result)
	})
}

func TestStripePaymentManager_CreateCustomer(T *testing.T) {
	T.Parallel()

	T.Run("sends the correct request", func(t *testing.T) {
		t.Parallel()

		pm, captured := newTestManager(t, func(string) (int, string) {
			return http.StatusOK, `{"id":"cus_test","object":"customer"}`
		})

		customer, err := pm.CreateCustomer(t.Context(), &capitalism.CustomerCreationInput{
			Email:          "buyer@example.com",
			Name:           "Buyer Person",
			Metadata:       map[string]string{"tier": "gold"},
			IdempotencyKey: "idem-cus-1",
		})
		must.NoError(t, err)
		must.NotNil(t, customer)
		test.EqOp(t, "cus_test", customer.ID)

		reqs := *captured
		must.SliceLen(t, 1, reqs)
		got := reqs[0]
		test.EqOp(t, http.MethodPost, got.method)
		test.EqOp(t, "/v1/customers", got.path)
		test.EqOp(t, "buyer@example.com", got.form.Get("email"))
		test.EqOp(t, "Buyer Person", got.form.Get("name"))
		test.EqOp(t, "gold", got.form.Get("metadata[tier]"))
		test.EqOp(t, "idem-cus-1", got.idempotencyKey)
	})

	T.Run("errors without an API key", func(t *testing.T) {
		t.Parallel()

		pm, err := NewPaymentManager(&Config{WebhookSecret: "whsec"})
		must.NoError(t, err)

		customer, err := pm.CreateCustomer(t.Context(), &capitalism.CustomerCreationInput{Email: "x@y.z"})
		test.Error(t, err)
		test.Nil(t, customer)
	})

	T.Run("errors on nil input", func(t *testing.T) {
		t.Parallel()

		pm, _ := newTestManager(t, func(string) (int, string) { return http.StatusOK, `{}` })

		customer, err := pm.CreateCustomer(t.Context(), nil)
		test.Error(t, err)
		test.Nil(t, customer)
	})

	T.Run("errors when the Stripe API rejects the request", func(t *testing.T) {
		t.Parallel()

		pm, _ := newTestManager(t, func(string) (int, string) {
			return http.StatusBadRequest, `{"error":{"message":"boom","type":"invalid_request_error"}}`
		})

		customer, err := pm.CreateCustomer(t.Context(), &capitalism.CustomerCreationInput{Email: "buyer@example.com"})
		test.Error(t, err)
		test.Nil(t, customer)
	})
}

func TestStripePaymentManager_CreateSubscription(T *testing.T) {
	T.Parallel()

	T.Run("sends the correct request", func(t *testing.T) {
		t.Parallel()

		pm, captured := newTestManager(t, func(string) (int, string) {
			return http.StatusOK, `{"id":"sub_test","object":"subscription"}`
		})

		subscription, err := pm.CreateSubscription(t.Context(), &capitalism.SubscriptionCreationInput{
			CustomerID:     "cus_abc",
			PriceID:        "price_xyz",
			IdempotencyKey: "idem-sub-1",
		})
		must.NoError(t, err)
		must.NotNil(t, subscription)
		test.EqOp(t, "sub_test", subscription.ID)

		reqs := *captured
		must.SliceLen(t, 1, reqs)
		got := reqs[0]
		test.EqOp(t, http.MethodPost, got.method)
		test.EqOp(t, "/v1/subscriptions", got.path)
		test.EqOp(t, "cus_abc", got.form.Get("customer"))
		test.EqOp(t, "price_xyz", got.form.Get("items[0][price]"))
		test.EqOp(t, "idem-sub-1", got.idempotencyKey)
		// Stripe omits the client secret unless it is asked for.
		test.EqOp(t, "latest_invoice.confirmation_secret", got.form.Get("expand[0]"))
		// Unasked, how the first payment is collected stays Stripe's default.
		test.False(t, got.form.Has("payment_behavior"))
		test.False(t, got.form.Has("payment_settings[save_default_payment_method]"))
	})

	T.Run("defers the first payment when asked to", func(t *testing.T) {
		t.Parallel()

		pm, captured := newTestManager(t, func(string) (int, string) {
			return http.StatusOK, `{"id":"sub_test","object":"subscription","status":"incomplete"}`
		})

		_, err := pm.CreateSubscription(t.Context(), &capitalism.SubscriptionCreationInput{
			CustomerID:   "cus_abc",
			PriceID:      "price_xyz",
			DeferPayment: true,
		})
		must.NoError(t, err)

		reqs := *captured
		must.SliceLen(t, 1, reqs)
		test.EqOp(t, "default_incomplete", reqs[0].form.Get("payment_behavior"))
		test.EqOp(t, "on_subscription", reqs[0].form.Get("payment_settings[save_default_payment_method]"))
		test.EqOp(t, "latest_invoice.confirmation_secret", reqs[0].form.Get("expand[0]"))
	})

	T.Run("reports an incomplete subscription and the secret that finishes it", func(t *testing.T) {
		t.Parallel()

		start := time.Date(2026, time.September, 1, 12, 0, 0, 0, time.UTC)
		end := time.Date(2026, time.October, 1, 12, 0, 0, 0, time.UTC)

		pm, _ := newTestManager(t, func(string) (int, string) {
			return http.StatusOK, fmt.Sprintf(`{
				"id": "sub_test",
				"object": "subscription",
				"status": "incomplete",
				"items": {"object": "list", "data": [{"id": "si_1", "current_period_start": %d, "current_period_end": %d}]},
				"latest_invoice": {"id": "in_1", "object": "invoice", "confirmation_secret": {"client_secret": "pi_1_secret_2", "type": "payment_intent"}}
			}`, start.Unix(), end.Unix())
		})
		obs := observability.NewRecordingObserver()
		pm.o11y = obs

		subscription, err := pm.CreateSubscription(t.Context(), &capitalism.SubscriptionCreationInput{CustomerID: "cus_abc", PriceID: "price_xyz"})
		must.NoError(t, err)
		test.Eq(t, &capitalism.Subscription{
			ID:                 "sub_test",
			Status:             capitalism.SubscriptionStatusIncomplete,
			ProviderStatus:     "incomplete",
			ClientSecret:       "pi_1_secret_2",
			CurrentPeriodStart: &start,
			CurrentPeriodEnd:   &end,
		}, subscription)

		obs.ObservedOperationWithData(t, map[string]any{
			"stripe.subscription_id":         "sub_test",
			"capitalism.subscription_status": "incomplete",
		})
	})

	T.Run("carries no secret when the invoice was not expanded", func(t *testing.T) {
		t.Parallel()

		pm, _ := newTestManager(t, func(string) (int, string) {
			return http.StatusOK, `{"id":"sub_test","object":"subscription","status":"active","latest_invoice":"in_1"}`
		})

		subscription, err := pm.CreateSubscription(t.Context(), &capitalism.SubscriptionCreationInput{CustomerID: "cus_abc", PriceID: "price_xyz"})
		must.NoError(t, err)
		test.EqOp(t, capitalism.SubscriptionStatusActive, subscription.Status)
		test.EqOp(t, "", subscription.ClientSecret)
	})

	T.Run("errors on nil input", func(t *testing.T) {
		t.Parallel()

		pm, _ := newTestManager(t, func(string) (int, string) { return http.StatusOK, `{}` })

		subscription, err := pm.CreateSubscription(t.Context(), nil)
		test.Error(t, err)
		test.Nil(t, subscription)
	})

	T.Run("errors without an API key", func(t *testing.T) {
		t.Parallel()

		pm, err := NewPaymentManager(&Config{WebhookSecret: "whsec"})
		must.NoError(t, err)

		subscription, err := pm.CreateSubscription(t.Context(), &capitalism.SubscriptionCreationInput{CustomerID: "cus_abc", PriceID: "price_xyz"})
		test.Error(t, err)
		test.Nil(t, subscription)
	})
}

func TestStripePaymentManager_CancelSubscription(T *testing.T) {
	T.Parallel()

	for name, opts := range map[string]*capitalism.SubscriptionCancellationOptions{
		"nil options":  nil,
		"zero options": {},
	} {
		T.Run("cancels immediately with "+name, func(t *testing.T) {
			t.Parallel()

			pm, captured := newTestManager(t, func(string) (int, string) {
				return http.StatusOK, `{"id":"sub_test","object":"subscription","status":"canceled"}`
			})

			subscription, err := pm.CancelSubscription(t.Context(), "sub_test", opts)
			must.NoError(t, err)
			must.NotNil(t, subscription)
			test.EqOp(t, "sub_test", subscription.ID)
			test.EqOp(t, capitalism.SubscriptionStatusCanceled, subscription.Status)

			reqs := *captured
			must.SliceLen(t, 1, reqs)
			test.EqOp(t, http.MethodDelete, reqs[0].method)
			test.EqOp(t, "/v1/subscriptions/sub_test", reqs[0].path)
		})
	}

	T.Run("cancels at period end", func(t *testing.T) {
		t.Parallel()

		end := time.Date(2026, time.October, 1, 12, 0, 0, 0, time.UTC)

		pm, captured := newTestManager(t, func(string) (int, string) {
			return http.StatusOK, fmt.Sprintf(`{
				"id": "sub_test",
				"object": "subscription",
				"status": "active",
				"cancel_at_period_end": true,
				"items": {"object": "list", "data": [{"id": "si_1", "current_period_end": %d}]}
			}`, end.Unix())
		})

		subscription, err := pm.CancelSubscription(t.Context(), "sub_test", &capitalism.SubscriptionCancellationOptions{AtPeriodEnd: true})
		must.NoError(t, err)
		must.NotNil(t, subscription)

		// Still active, because it is: the period end is when that changes.
		test.EqOp(t, capitalism.SubscriptionStatusActive, subscription.Status)
		must.NotNil(t, subscription.CurrentPeriodEnd)
		test.True(t, end.Equal(*subscription.CurrentPeriodEnd))

		reqs := *captured
		must.SliceLen(t, 1, reqs)
		test.EqOp(t, http.MethodPost, reqs[0].method)
		test.EqOp(t, "/v1/subscriptions/sub_test", reqs[0].path)
		test.EqOp(t, "true", reqs[0].form.Get("cancel_at_period_end"))
	})

	T.Run("errors on an empty ID", func(t *testing.T) {
		t.Parallel()

		pm, captured := newTestManager(t, func(string) (int, string) { return http.StatusOK, `{}` })

		subscription, err := pm.CancelSubscription(t.Context(), "", nil)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
		test.Nil(t, subscription)
		test.SliceEmpty(t, *captured)
	})

	T.Run("errors without an API key", func(t *testing.T) {
		t.Parallel()

		pm, err := NewPaymentManager(&Config{WebhookSecret: "whsec"})
		must.NoError(t, err)

		subscription, err := pm.CancelSubscription(t.Context(), "sub_test", nil)
		test.ErrorIs(t, err, ErrAPIKeyNotConfigured)
		test.Nil(t, subscription)
	})

	T.Run("errors when the Stripe API rejects the request", func(t *testing.T) {
		t.Parallel()

		pm, _ := newTestManager(t, func(string) (int, string) {
			return http.StatusNotFound, `{"error":{"message":"No such subscription","type":"invalid_request_error"}}`
		})

		for _, atPeriodEnd := range []bool{false, true} {
			subscription, err := pm.CancelSubscription(t.Context(), "sub_test", &capitalism.SubscriptionCancellationOptions{AtPeriodEnd: atPeriodEnd})
			test.Error(t, err)
			test.Nil(t, subscription)
		}
	})
}

func TestStripePaymentManager_HandleEventWebhook_ReturnsEvent(T *testing.T) {
	T.Parallel()

	signedRequest := signedWebhookRequest

	newManager := func(t *testing.T) (*PaymentManager, string) {
		t.Helper()

		secret, err := random.GenerateHexEncodedString(t.Context(), 32)
		must.NoError(t, err)

		pm, err := NewPaymentManager(&Config{WebhookSecret: config.Secret(secret)})
		must.NoError(t, err)

		return pm, secret
	}

	T.Run("hands the verified event back to the caller", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		req := signedRequest(t, pm, secret, &stripe.Event{
			APIVersion: stripeAPIVersion,
			ID:         "evt_test_123",
			Data:       &stripe.EventData{Raw: []byte(`{"id":"pi_1"}`)},
			Type:       stripe.EventTypePaymentIntentSucceeded,
		})

		// The whole point of the return: observing a delivery no longer takes a callback
		// registered with the constructor, and so no longer takes naming this package.
		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)

		test.EqOp(t, "evt_test_123", event.ID)
		test.EqOp(t, string(stripe.EventTypePaymentIntentSucceeded), event.Type)
		test.Eq(t, []byte(`{"id":"pi_1"}`), event.Payload)
	})

	T.Run("maps every subscription status Stripe reports", func(t *testing.T) {
		t.Parallel()

		// Every status stripe-go v87 declares, paired with what this module calls it. It is
		// spelled out rather than derived from the mapping table so that the table and the
		// expectation cannot drift together into agreeing on the wrong thing.
		for _, tc := range []struct {
			stripeStatus stripe.SubscriptionStatus
			want         capitalism.SubscriptionStatus
		}{
			{stripe.SubscriptionStatusIncomplete, capitalism.SubscriptionStatusIncomplete},
			{stripe.SubscriptionStatusIncompleteExpired, capitalism.SubscriptionStatusIncompleteExpired},
			{stripe.SubscriptionStatusTrialing, capitalism.SubscriptionStatusTrialing},
			{stripe.SubscriptionStatusActive, capitalism.SubscriptionStatusActive},
			{stripe.SubscriptionStatusPastDue, capitalism.SubscriptionStatusPastDue},
			{stripe.SubscriptionStatusCanceled, capitalism.SubscriptionStatusCanceled},
			{stripe.SubscriptionStatusUnpaid, capitalism.SubscriptionStatusUnpaid},
			{stripe.SubscriptionStatusPaused, capitalism.SubscriptionStatusPaused},
		} {
			t.Run(string(tc.stripeStatus), func(t *testing.T) {
				t.Parallel()

				pm, secret := newManager(t)

				req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionUpdated, `{
					"id": "sub_123",
					"customer": "cus_123",
					"status": "`+string(tc.stripeStatus)+`"
				}`))

				event, err := pm.HandleEventWebhook(req)
				must.NoError(t, err)
				must.NotNil(t, event)
				must.NotNil(t, event.Subscription)

				test.EqOp(t, tc.want, event.Subscription.Status)
				test.True(t, event.Subscription.Status.Known())
				test.EqOp(t, string(tc.stripeStatus), event.Subscription.ProviderStatus)
				test.EqOp(t, "sub_123", event.Subscription.ID)
				test.EqOp(t, "cus_123", event.Subscription.CustomerID)
			})
		}
	})

	T.Run("reports a status it does not recognize as unknown", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionUpdated, `{
			"id": "sub_123",
			"customer": "cus_123",
			"status": "gone_fishing"
		}`))

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)
		must.NotNil(t, event.Subscription)

		// The delivery is genuine, so it is not rejected — but a status this module has
		// never seen must not arrive looking like one of the eight it has. A consumer
		// cutting off an account reads Known() before it reads Status.
		test.EqOp(t, capitalism.SubscriptionStatusUnknown, event.Subscription.Status)
		test.False(t, event.Subscription.Status.Known())
		test.EqOp(t, "gone_fishing", event.Subscription.ProviderStatus)
	})

	T.Run("reads a customer Stripe expanded into an object", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		// The same field arrives as an ID or as the whole customer depending on how the
		// endpoint is configured, and a webhook handler does not get to choose which.
		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionCreated, `{
			"id": "sub_123",
			"customer": {"id": "cus_expanded", "object": "customer"},
			"status": "active"
		}`))

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)
		must.NotNil(t, event.Subscription)

		test.EqOp(t, "cus_expanded", event.Subscription.CustomerID)
		test.EqOp(t, capitalism.SubscriptionStatusActive, event.Subscription.Status)
	})

	T.Run("reports a cancellation as the status on the deleted subscription", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionDeleted, `{
			"id": "sub_123",
			"customer": "cus_123",
			"status": "canceled"
		}`))

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)
		must.NotNil(t, event.Subscription)

		test.EqOp(t, capitalism.SubscriptionStatusCanceled, event.Subscription.Status)
	})

	T.Run("leaves the customer empty when the subscription names none", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionUpdated, `{"id":"sub_123","status":"active"}`))

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)
		must.NotNil(t, event.Subscription)

		// A verified delivery is still whatever its sender chose to send; the customer
		// pointer is not dereferenced on trust.
		test.EqOp(t, "", event.Subscription.CustomerID)
	})

	T.Run("errors on a subscription that does not decode", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionUpdated, `["not","a","subscription"]`))

		event, err := pm.HandleEventWebhook(req)
		test.Error(t, err)
		test.Nil(t, event)
	})

	T.Run("carries the period the subscription is paid through", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		// The two boundaries a consumer would otherwise have to invent. Stripe reports
		// them as Unix seconds on every subscription event.
		start := time.Date(2026, time.September, 1, 12, 0, 0, 0, time.UTC)
		end := time.Date(2026, time.October, 1, 12, 0, 0, 0, time.UTC)

		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionUpdated, fmt.Sprintf(`{
			"id": "sub_123",
			"customer": "cus_123",
			"status": "active",
			"current_period_start": %d,
			"current_period_end": %d
		}`, start.Unix(), end.Unix())))

		obs := observability.NewRecordingObserver()
		pm.o11y = obs

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)
		must.NotNil(t, event.Subscription)

		must.NotNil(t, event.Subscription.CurrentPeriodStart)
		must.NotNil(t, event.Subscription.CurrentPeriodEnd)
		test.True(t, start.Equal(*event.Subscription.CurrentPeriodStart))
		test.True(t, end.Equal(*event.Subscription.CurrentPeriodEnd))

		// UTC rather than whatever zone the decoding process runs in, so the same
		// delivery does not mean two things on two machines.
		test.EqOp(t, time.UTC, event.Subscription.CurrentPeriodEnd.Location())

		obs.ObservedOperationWithData(t, map[string]any{
			"capitalism.current_period_end": end.Format(time.RFC3339),
		})
	})

	T.Run("leaves the period absent when Stripe reported none", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		// stripe-go decodes these as plain int64, so an omitted timestamp arrives as
		// zero. Nil is the only way to say "Stripe did not tell us"; the epoch would
		// say the subscription lapsed in 1970.
		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionUpdated, `{
			"id": "sub_123",
			"customer": "cus_123",
			"status": "active"
		}`))

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)
		must.NotNil(t, event.Subscription)

		test.Nil(t, event.Subscription.CurrentPeriodStart)
		test.Nil(t, event.Subscription.CurrentPeriodEnd)
	})

	T.Run("carries the price and product the subscription buys", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		// What a consumer places a new subscription against. Stripe reports the product
		// either as an ID or as an expanded object; stripe-go absorbs the difference.
		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionCreated, `{
			"id": "sub_123",
			"customer": "cus_123",
			"status": "active",
			"items": {"object": "list", "data": [
				{"id": "si_1", "price": {"id": "price_monthly", "product": "prod_pro"}}
			]}
		}`))

		obs := observability.NewRecordingObserver()
		pm.o11y = obs

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)
		must.NotNil(t, event.Subscription)

		test.EqOp(t, "price_monthly", event.Subscription.PriceID)
		test.EqOp(t, "prod_pro", event.Subscription.ProductID)

		obs.ObservedOperationWithData(t, map[string]any{
			"stripe.price_id":   "price_monthly",
			"stripe.product_id": "prod_pro",
		})
	})

	T.Run("reads an expanded product the same as its ID", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionCreated, `{
			"id": "sub_123",
			"status": "active",
			"items": {"object": "list", "data": [
				{"id": "si_1", "price": {"id": "price_monthly", "product": {"id": "prod_pro", "object": "product"}}}
			]}
		}`))

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event.Subscription)

		test.EqOp(t, "price_monthly", event.Subscription.PriceID)
		test.EqOp(t, "prod_pro", event.Subscription.ProductID)
	})

	T.Run("keeps the product its items agree on when their prices differ", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		// A base price and a metered add-on of one product: there is no single price,
		// and the first of two is not one, but there is a single product.
		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionUpdated, `{
			"id": "sub_123",
			"status": "active",
			"items": {"object": "list", "data": [
				{"id": "si_1", "price": {"id": "price_base", "product": "prod_pro"}},
				{"id": "si_2", "price": {"id": "price_seats", "product": "prod_pro"}}
			]}
		}`))

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event.Subscription)

		test.EqOp(t, "", event.Subscription.PriceID)
		test.EqOp(t, "prod_pro", event.Subscription.ProductID)
	})

	T.Run("names neither when the items disagree on both", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionUpdated, `{
			"id": "sub_123",
			"status": "active",
			"items": {"object": "list", "data": [
				{"id": "si_1", "price": {"id": "price_pro", "product": "prod_pro"}},
				{"id": "si_2", "price": {"id": "price_addon", "product": "prod_addon"}}
			]}
		}`))

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event.Subscription)

		test.EqOp(t, "", event.Subscription.PriceID)
		test.EqOp(t, "", event.Subscription.ProductID)
	})

	T.Run("leaves the price and product absent when Stripe reported none", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		// Items absent, items empty, an item with no price, and a price with no product
		// all name less than a full placement; none of them is dereferenced on trust.
		for items, wantPrice := range map[string]string{
			``:                "",
			`, "items": null`: "",
			`, "items": {"object": "list", "data": []}`:                                           "",
			`, "items": {"object": "list", "data": [null, {"id": "si_1"}]}`:                       "",
			`, "items": {"object": "list", "data": [{"id": "si_1", "price": {"id": "price_x"}}]}`: "price_x",
		} {
			req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionUpdated,
				`{"id": "sub_123", "status": "active"`+items+`}`))

			event, err := pm.HandleEventWebhook(req)
			must.NoError(t, err, must.Sprintf("items %q", items))
			must.NotNil(t, event.Subscription, must.Sprintf("items %q", items))

			test.EqOp(t, wantPrice, event.Subscription.PriceID, test.Sprintf("items %q", items))
			test.EqOp(t, "", event.Subscription.ProductID, test.Sprintf("items %q", items))
		}
	})

	T.Run("keeps the raw payload for a consumer with its own stripe-go", func(t *testing.T) {
		t.Parallel()

		pm, secret := newManager(t)

		raw := `{"id":"sub_123","customer":"cus_123","status":"active","cancel_at_period_end":true}`
		req := signedRequest(t, pm, secret, subscriptionEvent(t, stripe.EventTypeCustomerSubscriptionUpdated, raw))

		event, err := pm.HandleEventWebhook(req)
		must.NoError(t, err)
		must.NotNil(t, event)

		// Everything richer than the status is still decodable by the caller, with whatever
		// stripe-go version it pins — which is why Payload stays bytes.
		var decoded stripe.Subscription
		must.NoError(t, json.Unmarshal(event.Payload, &decoded))
		test.True(t, decoded.CancelAtPeriodEnd)
	})
}

// subscriptionEvent builds a customer.subscription.* event carrying raw as its data object.
func subscriptionEvent(t *testing.T, eventType stripe.EventType, raw string) *stripe.Event {
	t.Helper()

	return &stripe.Event{
		APIVersion: stripeAPIVersion,
		ID:         "evt_sub_123",
		Data:       &stripe.EventData{Raw: json.RawMessage(raw)},
		Type:       eventType,
	}
}
