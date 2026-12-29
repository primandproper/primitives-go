package capitalismcfg

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/primandproper/primitives-go/v3/capitalism"
	"github.com/primandproper/primitives-go/v3/capitalism/stripe"
	"github.com/primandproper/primitives-go/v3/config"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// recordingTransport answers every request with body and keeps the path of each one, standing
// in for the network so a test can see which client a Stripe call went out through.
type recordingTransport struct {
	body  string
	paths []string
	mu    sync.Mutex
}

func (rt *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.paths = append(rt.paths, req.URL.Path)
	rt.mu.Unlock()

	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(rt.body)),
		Request:    req,
	}, nil
}

func (rt *recordingTransport) recorded() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	return append([]string(nil), rt.paths...)
}

func TestWithStripeOptions(T *testing.T) {
	T.Parallel()

	T.Run("collects the options in order", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{
			WithStripeOptions(stripe.WithHTTPClient(&http.Client{})),
			WithStripeOptions(stripe.WithLogger(loggingnoop.NewLogger()), nil),
		})

		test.SliceLen(t, 3, o.stripe)
		// The shared observability, then the passthroughs, so a passthrough wins.
		test.SliceLen(t, 6, o.stripeOptions())
	})

	T.Run("carries no options when none are given", func(t *testing.T) {
		t.Parallel()

		o := newOptions(nil)

		test.SliceLen(t, 0, o.stripe)
		test.SliceLen(t, 3, o.stripeOptions())
	})

	T.Run("sends a configured payment manager's calls through the caller's client", func(t *testing.T) {
		t.Parallel()

		transport := &recordingTransport{body: `{"id":"cus_test","object":"customer"}`}

		manager, err := NewPaymentManager(t.Context(), &Config{
			Provider: StripeProvider,
			Stripe:   &stripe.Config{APIKey: "sk_test_123", WebhookSecret: config.Secret(t.Name())},
		}, WithStripeOptions(stripe.WithHTTPClient(&http.Client{Transport: transport})))
		must.NoError(t, err)

		customer, err := manager.CreateCustomer(t.Context(), &capitalism.CustomerCreationInput{Email: "buyer@example.com"})
		must.NoError(t, err)
		must.NotNil(t, customer)
		test.EqOp(t, "cus_test", customer.ID)

		test.Eq(t, []string{"/v1/customers"}, transport.recorded())
	})

	T.Run("sends a configured usage reporter's calls through the caller's client", func(t *testing.T) {
		t.Parallel()

		transport := &recordingTransport{body: `{"object":"billing.meter_event","identifier":"idem-1"}`}

		reporter, err := NewUsageReporter(t.Context(), &Config{
			Provider: StripeProvider,
			Stripe:   &stripe.Config{APIKey: "sk_test_123"},
		}, WithStripeOptions(stripe.WithHTTPClient(&http.Client{Transport: transport})))
		must.NoError(t, err)

		must.NoError(t, reporter.ReportUsage(t.Context(), &capitalism.UsageReportInput{
			CustomerID:     "cus_abc",
			MeterName:      "api_calls",
			Quantity:       3,
			IdempotencyKey: "idem-1",
		}))

		test.Eq(t, []string{"/v1/billing/meter_events"}, transport.recorded())
	})

	T.Run("is ignored when another provider is configured", func(t *testing.T) {
		t.Parallel()

		manager, err := NewPaymentManager(t.Context(), &Config{Provider: NoopProvider},
			WithStripeOptions(stripe.WithHTTPClient(&http.Client{})))
		must.NoError(t, err)
		test.NotNil(t, manager)
	})
}
