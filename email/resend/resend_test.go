package resend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/email"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type sendEmailResponse struct {
	Id string `json:"id"`
}

// resendPayload mirrors the JSON body Resend's SDK posts to /emails, enough to
// assert the outbound request carried the fields SendEmail was told to send.
type resendPayload struct {
	ReplyTo *string  `json:"reply_to"`
	From    string   `json:"from"`
	Subject string   `json:"subject"`
	Html    string   `json:"html"`
	To      []string `json:"to"`
}

// newRecordingEmailer builds an Emailer with a RecordingObserver swapped in, so a
// test can both drive SendEmail and assert which fields it observed.
func newRecordingEmailer(t *testing.T, cfg *Config, client *http.Client, baseURL string) (*Emailer, *observability.RecordingObserver) {
	t.Helper()

	c, err := NewResendEmailer(cfg, client, cbnoop.NewCircuitBreaker())
	must.NotNil(t, c)
	must.NoError(t, err)

	parsed, err := url.Parse(baseURL + "/")
	must.NoError(t, err)
	c.client.BaseURL = parsed

	obs := observability.NewRecordingObserver()
	c.o11y = obs

	return c, obs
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

func TestNewResendEmailer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{APIToken: config.Secret(t.Name())}

		client, err := NewResendEmailer(cfg, &http.Client{}, cbnoop.NewCircuitBreaker())
		must.NotNil(t, client)
		must.NoError(t, err)
	})

	T.Run("with missing config", func(t *testing.T) {
		t.Parallel()

		client, err := NewResendEmailer(nil, &http.Client{}, cbnoop.NewCircuitBreaker())
		must.Nil(t, client)
		must.Error(t, err)
	})

	T.Run("with missing config API token", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		client, err := NewResendEmailer(cfg, &http.Client{}, cbnoop.NewCircuitBreaker())
		must.Nil(t, client)
		must.Error(t, err)
	})

	T.Run("with missing HTTP client", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{APIToken: config.Secret(t.Name())}

		client, err := NewResendEmailer(cfg, nil, cbnoop.NewCircuitBreaker())
		must.Nil(t, client)
		must.Error(t, err)
	})
}

func TestResendEmailer_SendEmail(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			must.NoError(t, json.NewEncoder(res).Encode(sendEmailResponse{Id: t.Name()}))
		}))

		c, obs := newRecordingEmailer(t, &Config{APIToken: config.Secret(t.Name())}, ts.Client(), ts.URL)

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
		var gotBody resendPayload
		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			must.NoError(t, json.NewDecoder(req.Body).Decode(&gotBody))
			must.NoError(t, json.NewEncoder(res).Encode(sendEmailResponse{Id: t.Name()}))
		}))

		c, _ := newRecordingEmailer(t, &Config{APIToken: config.Secret(t.Name())}, ts.Client(), ts.URL)

		details := &email.OutboundEmailMessage{
			ToAddress:   "recipient@example.com",
			ToName:      "Recipient Name",
			FromAddress: "sender@example.com",
			FromName:    "Sender Name",
			Subject:     "the subject line",
			HTMLContent: "<p>the html body</p>",
		}
		must.NoError(t, c.SendEmail(t.Context(), details))

		test.EqOp(t, email.FormatAddress(details.FromName, details.FromAddress), gotBody.From)
		must.SliceLen(t, 1, gotBody.To)
		test.EqOp(t, email.FormatAddress(details.ToName, details.ToAddress), gotBody.To[0])
		test.EqOp(t, details.Subject, gotBody.Subject)
		test.EqOp(t, details.HTMLContent, gotBody.Html)
	})

	T.Run("sets Reply-To only when the message names one", func(t *testing.T) {
		t.Parallel()

		var gotBody resendPayload
		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			gotBody = resendPayload{}
			must.NoError(t, json.NewDecoder(req.Body).Decode(&gotBody))
			must.NoError(t, json.NewEncoder(res).Encode(sendEmailResponse{Id: t.Name()}))
		}))

		c, _ := newRecordingEmailer(t, &Config{APIToken: config.Secret(t.Name())}, ts.Client(), ts.URL)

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

	T.Run("with error executing request", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			time.Sleep(time.Hour)
		}))

		client := ts.Client()
		client.Timeout = time.Millisecond

		c, obs := newRecordingEmailer(t, &Config{APIToken: config.Secret(t.Name())}, client, ts.URL)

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

		c, obs := newRecordingEmailer(t, &Config{APIToken: config.Secret(t.Name())}, ts.Client(), ts.URL)

		details := testEmailMessage(t)
		must.Error(t, c.SendEmail(t.Context(), details))

		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.EmailSubjectKey:   details.Subject,
			keys.EmailToAddressKey: details.ToAddress,
		})
		must.SliceLen(t, 1, op.Errors)
	})
}
