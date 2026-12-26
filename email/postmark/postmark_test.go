package postmark

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/email"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"

	"github.com/mrz1836/postmark"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
)

type emailResponse struct {
	Message     string `json:"Message"`
	MessageID   string `json:"MessageID"`
	SubmittedAt string `json:"SubmittedAt"`
	To          string `json:"To"`
	ErrorCode   int64  `json:"ErrorCode"`
}

// postmarkPayload mirrors the JSON body the Postmark client posts to /email,
// enough to assert the outbound request carried the fields SendEmail was told
// to send.
type postmarkPayload struct {
	ReplyTo  *string `json:"ReplyTo"`
	From     string  `json:"From"`
	To       string  `json:"To"`
	Subject  string  `json:"Subject"`
	HtmlBody string  `json:"HtmlBody"`
}

// newRecordingEmailer builds an Emailer with a RecordingObserver swapped in, so a
// test can both drive SendEmail and assert which fields it observed.
func newRecordingEmailer(t *testing.T, cfg *Config, client *http.Client) (*Emailer, *observability.RecordingObserver) {
	t.Helper()

	c, err := NewPostmarkEmailer(cfg, client, cbnoop.NewCircuitBreaker())
	must.NotNil(t, c)
	must.NoError(t, err)

	obs := observability.NewRecordingObserver()
	c.o11y = obs

	return c, obs
}

// sendOutcome holds the mocks a send reports its result to.
type sendOutcome struct {
	breaker *circuitbreakingmock.CircuitBreakerMock
	sends   *metricsmock.Int64CounterMock
	errors  *metricsmock.Int64CounterMock
}

// newOutcomeEmailer builds a recording Emailer whose breaker and counters are
// mocks, so a test can assert how a send was scored.
func newOutcomeEmailer(t *testing.T, ts *httptest.Server) (*Emailer, *observability.RecordingObserver, *sendOutcome) {
	t.Helper()

	c, obs := newRecordingEmailer(t, &Config{ServerToken: config.Secret(t.Name()), BaseURL: ts.URL}, ts.Client())

	add := func(context.Context, int64, ...metric.AddOption) {}
	outcome := &sendOutcome{
		breaker: &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return false },
			FailedFunc:        func() {},
			SucceededFunc:     func() {},
		},
		sends:  &metricsmock.Int64CounterMock{AddFunc: add},
		errors: &metricsmock.Int64CounterMock{AddFunc: add},
	}
	c.circuitBreaker = outcome.breaker
	c.sendCounter = outcome.sends
	c.errorCounter = outcome.errors

	return c, obs, outcome
}

func testEmailMessage(t *testing.T) *email.OutboundEmailMessage {
	t.Helper()

	return &email.OutboundEmailMessage{
		ToAddress:   t.Name(),
		ToName:      t.Name(),
		FromAddress: t.Name(),
		FromName:    t.Name(),
		Subject:     t.Name(),
		HTMLContent: t.Name(),
	}
}

func TestNewPostmarkEmailer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{ServerToken: config.Secret(t.Name())}

		client, err := NewPostmarkEmailer(cfg, &http.Client{}, cbnoop.NewCircuitBreaker())
		must.NotNil(t, client)
		must.NoError(t, err)
	})

	T.Run("with missing config", func(t *testing.T) {
		t.Parallel()

		client, err := NewPostmarkEmailer(nil, &http.Client{}, cbnoop.NewCircuitBreaker())
		must.Nil(t, client)
		must.Error(t, err)
	})

	T.Run("with missing server token", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		client, err := NewPostmarkEmailer(cfg, &http.Client{}, cbnoop.NewCircuitBreaker())
		must.Nil(t, client)
		must.Error(t, err)
	})

	T.Run("with missing HTTP client", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{ServerToken: config.Secret(t.Name())}

		client, err := NewPostmarkEmailer(cfg, nil, cbnoop.NewCircuitBreaker())
		must.Nil(t, client)
		must.Error(t, err)
	})
}

func TestPostmarkEmailer_SendEmail(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			must.NoError(t, json.NewEncoder(res).Encode(&emailResponse{
				ErrorCode:   0,
				Message:     "OK",
				MessageID:   t.Name(),
				SubmittedAt: "2010-11-26T12:01:05-05:00",
				To:          t.Name(),
			}))
		}))

		c, obs := newRecordingEmailer(t, &Config{ServerToken: config.Secret(t.Name()), BaseURL: ts.URL}, ts.Client())

		details := testEmailMessage(t)
		must.NoError(t, c.SendEmail(t.Context(), details))

		obs.ObservedOperationWithData(t, map[string]any{
			keys.EmailSubjectKey:   details.Subject,
			keys.EmailToAddressKey: details.ToAddress,
		})
	})

	T.Run("sends the correct request shape", func(t *testing.T) {
		t.Parallel()

		// Distinct values per field so a from/to or subject/body swap (the shape
		// of the C-08 bug) fails this test rather than sliding through.
		var (
			gotBody                      postmarkPayload
			gotMethod, gotPath, gotToken string
		)
		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			gotMethod, gotPath, gotToken = req.Method, req.URL.Path, req.Header.Get("X-Postmark-Server-Token")
			must.NoError(t, json.NewDecoder(req.Body).Decode(&gotBody))
			must.NoError(t, json.NewEncoder(res).Encode(&emailResponse{Message: "OK", MessageID: t.Name(), SubmittedAt: "2010-11-26T12:01:05-05:00"}))
		}))
		t.Cleanup(ts.Close)

		// The trailing slash is deliberate: the client joins the base to the path
		// with a separator of its own, so it must be trimmed off.
		c, _ := newRecordingEmailer(t, &Config{ServerToken: "the server token", BaseURL: ts.URL + "/"}, ts.Client())

		details := &email.OutboundEmailMessage{
			ToAddress:      "recipient@example.com",
			ToName:         "Recipient Name",
			FromAddress:    "sender@example.com",
			FromName:       "Sender Name",
			Subject:        "the subject line",
			HTMLContent:    "<p>the html body</p>",
			ReplyToAddress: "owner@example.com",
			ReplyToName:    "Owner Name",
		}
		must.NoError(t, c.SendEmail(t.Context(), details))

		test.EqOp(t, http.MethodPost, gotMethod)
		test.EqOp(t, "/email", gotPath)
		test.EqOp(t, "the server token", gotToken)
		test.EqOp(t, email.FormatAddress(details.FromName, details.FromAddress), gotBody.From)
		test.EqOp(t, email.FormatAddress(details.ToName, details.ToAddress), gotBody.To)
		test.EqOp(t, details.Subject, gotBody.Subject)
		test.EqOp(t, details.HTMLContent, gotBody.HtmlBody)
		must.NotNil(t, gotBody.ReplyTo)
		test.EqOp(t, details.ReplyTo(), *gotBody.ReplyTo)
	})

	T.Run("sets Reply-To only when the message names one", func(t *testing.T) {
		t.Parallel()

		var gotBody postmarkPayload
		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			gotBody = postmarkPayload{}
			must.NoError(t, json.NewDecoder(req.Body).Decode(&gotBody))
			must.NoError(t, json.NewEncoder(res).Encode(&emailResponse{Message: "OK", MessageID: t.Name(), SubmittedAt: "2010-11-26T12:01:05-05:00"}))
		}))

		c, _ := newRecordingEmailer(t, &Config{ServerToken: config.Secret(t.Name()), BaseURL: ts.URL}, ts.Client())

		details := &email.OutboundEmailMessage{
			ToAddress:      "recipient@example.com",
			FromAddress:    "sender@example.com",
			ReplyToAddress: "owner@example.com",
			ReplyToName:    "Owner, Studio",
			Subject:        "the subject line",
			HTMLContent:    "<p>the html body</p>",
		}
		must.NoError(t, c.SendEmail(t.Context(), details))
		must.NotNil(t, gotBody.ReplyTo)
		test.EqOp(t, `"Owner, Studio" <owner@example.com>`, *gotBody.ReplyTo)

		details.ReplyToAddress, details.ReplyToName = "", ""
		must.NoError(t, c.SendEmail(t.Context(), details))
		test.Nil(t, gotBody.ReplyTo)
	})

	T.Run("with nil message", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			res.WriteHeader(http.StatusInternalServerError)
		}))

		c, _ := newRecordingEmailer(t, &Config{ServerToken: config.Secret(t.Name()), BaseURL: ts.URL}, ts.Client())

		must.Error(t, c.SendEmail(t.Context(), nil))
	})

	T.Run("with error executing request", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			time.Sleep(time.Hour)
		}))

		client := ts.Client()
		client.Timeout = time.Millisecond

		c, obs := newRecordingEmailer(t, &Config{ServerToken: config.Secret(t.Name()), BaseURL: ts.URL}, client)

		details := testEmailMessage(t)
		must.Error(t, c.SendEmail(t.Context(), details))

		// Even though the send failed, the values must still have been observed,
		// and the failure itself recorded on the operation.
		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.EmailSubjectKey:   details.Subject,
			keys.EmailToAddressKey: details.ToAddress,
		})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("with invalid response code", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			res.WriteHeader(http.StatusInternalServerError)
		}))

		c, obs := newRecordingEmailer(t, &Config{ServerToken: config.Secret(t.Name()), BaseURL: ts.URL}, ts.Client())

		details := testEmailMessage(t)
		must.Error(t, c.SendEmail(t.Context(), details))

		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.EmailSubjectKey:   details.Subject,
			keys.EmailToAddressKey: details.ToAddress,
		})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("scores a success and records the message ID", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, _ *http.Request) {
			test.NoError(t, json.NewEncoder(res).Encode(&emailResponse{Message: "OK", MessageID: "the-message-id", SubmittedAt: "2010-11-26T12:01:05-05:00"}))
		}))
		t.Cleanup(ts.Close)

		c, obs, outcome := newOutcomeEmailer(t, ts)

		must.NoError(t, c.SendEmail(t.Context(), testEmailMessage(t)))

		obs.ObservedOperationWithData(t, map[string]any{"email.message_id": "the-message-id"})
		test.SliceLen(t, 1, outcome.breaker.SucceededCalls())
		test.SliceEmpty(t, outcome.breaker.FailedCalls())
		test.SliceLen(t, 1, outcome.sends.AddCalls())
		test.SliceEmpty(t, outcome.errors.AddCalls())
	})

	T.Run("scores an API error in a 200 response as a failure", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, _ *http.Request) {
			test.NoError(t, json.NewEncoder(res).Encode(&emailResponse{ErrorCode: 406, Message: "inactive recipient", SubmittedAt: "2010-11-26T12:01:05-05:00"}))
		}))
		t.Cleanup(ts.Close)

		c, _, outcome := newOutcomeEmailer(t, ts)

		must.ErrorIs(t, c.SendEmail(t.Context(), testEmailMessage(t)), postmark.ErrEmailFailed)

		test.SliceLen(t, 1, outcome.breaker.FailedCalls())
		test.SliceEmpty(t, outcome.breaker.SucceededCalls())
		test.SliceLen(t, 1, outcome.errors.AddCalls())
		test.SliceEmpty(t, outcome.sends.AddCalls())
	})

	T.Run("scores an error status as a failure", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, _ *http.Request) {
			res.WriteHeader(http.StatusUnprocessableEntity)
			test.NoError(t, json.NewEncoder(res).Encode(&emailResponse{ErrorCode: 300, Message: "invalid email request"}))
		}))
		t.Cleanup(ts.Close)

		c, _, outcome := newOutcomeEmailer(t, ts)

		var apiErr postmark.APIError
		must.ErrorAs(t, c.SendEmail(t.Context(), testEmailMessage(t)), &apiErr)
		test.EqOp(t, int64(300), apiErr.ErrorCode)

		test.SliceLen(t, 1, outcome.breaker.FailedCalls())
		test.SliceEmpty(t, outcome.breaker.SucceededCalls())
		test.SliceLen(t, 1, outcome.errors.AddCalls())
		test.SliceEmpty(t, outcome.sends.AddCalls())
	})

	T.Run("with an already cancelled context", func(t *testing.T) {
		t.Parallel()

		var requests atomic.Int64
		ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			requests.Add(1)
		}))
		t.Cleanup(ts.Close)

		c, _, outcome := newOutcomeEmailer(t, ts)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		must.ErrorIs(t, c.SendEmail(ctx, testEmailMessage(t)), context.Canceled)

		test.EqOp(t, int64(0), requests.Load())
		// The caller gave up, which says nothing against Postmark.
		test.SliceEmpty(t, outcome.breaker.FailedCalls())
		test.SliceLen(t, 1, outcome.breaker.SucceededCalls())
		test.SliceLen(t, 1, outcome.errors.AddCalls())
	})

	T.Run("cancelling aborts a send in flight", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)

		// The handler never answers: it cancels the caller's context once the
		// request has arrived, then waits for the client to hang up.
		ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			_, err := io.Copy(io.Discard, req.Body)
			test.NoError(t, err)
			cancel()
			<-req.Context().Done()
		}))
		t.Cleanup(ts.Close)

		c, _, _ := newOutcomeEmailer(t, ts)

		must.ErrorIs(t, c.SendEmail(ctx, testEmailMessage(t)), context.Canceled)
	})

	// net/http returns the context's cause in place of context.Canceled, so these
	// pin that a cancellation is still recognized when it carries one.
	T.Run("with a context already cancelled with a cause", func(t *testing.T) {
		t.Parallel()

		var requests atomic.Int64
		ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			requests.Add(1)
		}))
		t.Cleanup(ts.Close)

		c, _, outcome := newOutcomeEmailer(t, ts)

		cause := errors.New("shutting down")
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(cause)

		must.ErrorIs(t, c.SendEmail(ctx, testEmailMessage(t)), cause)

		test.EqOp(t, int64(0), requests.Load())
		test.SliceEmpty(t, outcome.breaker.FailedCalls())
		test.SliceLen(t, 1, outcome.breaker.SucceededCalls())
		test.SliceLen(t, 1, outcome.errors.AddCalls())
	})

	T.Run("cancelling with a cause does not count a send in flight as a failure", func(t *testing.T) {
		t.Parallel()

		cause := errors.New("shutting down")
		ctx, cancel := context.WithCancelCause(t.Context())
		t.Cleanup(func() { cancel(nil) })

		ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			_, err := io.Copy(io.Discard, req.Body)
			test.NoError(t, err)
			cancel(cause)
			<-req.Context().Done()
		}))
		t.Cleanup(ts.Close)

		c, _, outcome := newOutcomeEmailer(t, ts)

		must.ErrorIs(t, c.SendEmail(ctx, testEmailMessage(t)), cause)

		test.SliceEmpty(t, outcome.breaker.FailedCalls())
		test.SliceLen(t, 1, outcome.breaker.SucceededCalls())
		test.SliceLen(t, 1, outcome.errors.AddCalls())
	})
}
