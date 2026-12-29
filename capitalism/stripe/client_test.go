package stripe

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/primandproper/primitives-go/v3/capitalism"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// recordingTransport answers every request with body and keeps what it was sent, standing
// in for the network so a test can see which client a request went out through.
type recordingTransport struct {
	body     string
	requests []*http.Request
	mu       sync.Mutex
}

func (rt *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.requests = append(rt.requests, req)
	rt.mu.Unlock()

	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(rt.body)),
		Request:    req,
	}, nil
}

func (rt *recordingTransport) recorded() []*http.Request {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	return append([]*http.Request(nil), rt.requests...)
}

func TestWithHTTPClient(T *testing.T) {
	T.Parallel()

	T.Run("sends the payment manager's requests through the caller's client", func(t *testing.T) {
		t.Parallel()

		transport := &recordingTransport{body: `{"id":"cus_test","object":"customer"}`}

		pm, err := NewPaymentManager(&Config{APIKey: "sk_test_123"}, WithHTTPClient(&http.Client{Transport: transport}))
		must.NoError(t, err)

		customer, err := pm.CreateCustomer(t.Context(), &capitalism.CustomerCreationInput{Email: "buyer@example.com"})
		must.NoError(t, err)
		must.NotNil(t, customer)
		test.EqOp(t, "cus_test", customer.ID)

		// Through the injected transport, and so through whatever timeout, tracing and
		// circuit breaking the caller put on it, rather than stripe-go's package global.
		requests := transport.recorded()
		must.SliceLen(t, 1, requests)
		test.EqOp(t, http.MethodPost, requests[0].Method)
		test.EqOp(t, "api.stripe.com", requests[0].URL.Host)
		test.EqOp(t, "/v1/customers", requests[0].URL.Path)
	})

	T.Run("sends the usage reporter's requests through the caller's client", func(t *testing.T) {
		t.Parallel()

		transport := &recordingTransport{body: `{"object":"billing.meter_event","identifier":"idem-1"}`}

		reporter, err := NewUsageReporter(&Config{APIKey: "sk_test_123"}, WithHTTPClient(&http.Client{Transport: transport}))
		must.NoError(t, err)

		must.NoError(t, reporter.ReportUsage(t.Context(), &capitalism.UsageReportInput{
			CustomerID:     "cus_abc",
			MeterName:      "api_calls",
			Quantity:       3,
			IdempotencyKey: "idem-1",
		}))

		requests := transport.recorded()
		must.SliceLen(t, 1, requests)
		test.EqOp(t, "/v1/billing/meter_events", requests[0].URL.Path)
	})

	T.Run("sets the client on the options", func(t *testing.T) {
		t.Parallel()

		client := &http.Client{}
		o := newOptions([]Option{WithHTTPClient(client)})

		test.EqOp(t, client, o.httpClient)
	})
}

func TestLeveledLogger(T *testing.T) {
	T.Parallel()

	T.Run("forwards every level without panicking", func(t *testing.T) {
		t.Parallel()

		l := &leveledLogger{logger: loggingnoop.NewLogger()}

		l.Debugf("debug %d", 1)
		l.Infof("info %d", 2)
		l.Warnf("warn %d", 3)
		l.Errorf("error %d", 4)
	})
}
