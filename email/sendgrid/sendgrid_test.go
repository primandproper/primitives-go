package sendgrid

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/email"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// Minimal mirror of the SendGrid v3 mail-send payload, enough to assert the
// outbound request carried the fields SendEmail was told to send.
type (
	sgAddress struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	sgPersonalization struct {
		Subject string      `json:"subject"`
		To      []sgAddress `json:"to"`
	}
	sgContent struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	}
	sgPayload struct {
		ReplyTo          *sgAddress          `json:"reply_to"`
		From             sgAddress           `json:"from"`
		Subject          string              `json:"subject"`
		Personalizations []sgPersonalization `json:"personalizations"`
		Content          []sgContent         `json:"content"`
	}
)

// newRecordingEmailer builds an Emailer with a RecordingObserver swapped in, so a
// test can both drive SendEmail and assert which fields it observed.
func newRecordingEmailer(t *testing.T, cfg *Config, client *http.Client) (*Emailer, *observability.RecordingObserver) {
	t.Helper()

	c, err := NewSendGridEmailer(cfg, client)
	must.NotNil(t, c)
	must.NoError(t, err)

	obs := observability.NewRecordingObserver()
	c.o11y = obs

	return c, obs
}

func testEmailMessage(t *testing.T) *email.OutboundEmailMessage {
	t.Helper()

	return &email.OutboundEmailMessage{
		ToAddress:   "recipient@example.com",
		ToName:      t.Name(),
		FromAddress: "sender@example.com",
		FromName:    t.Name(),
		Subject:     t.Name(),
		HTMLContent: t.Name(),
	}
}

func TestNewSendGridEmailer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		client, err := NewSendGridEmailer(&Config{APIToken: config.Secret(t.Name())}, &http.Client{})
		must.NotNil(t, client)
		must.NoError(t, err)
	})
}

func TestSendGridEmailer_SendEmail(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			res.WriteHeader(http.StatusAccepted)
		}))

		c, obs := newRecordingEmailer(t, &Config{APIToken: config.Secret(t.Name())}, ts.Client())
		c.client.BaseURL = ts.URL

		details := testEmailMessage(t)
		must.NoError(t, sendError(c.SendEmail(t.Context(), details)))

		obs.ObservedOperationWithData(t, map[string]any{
			keys.EmailToAddressKey: details.ToAddress,
		})
	})

	T.Run("sends the correct request shape", func(t *testing.T) {
		t.Parallel()

		// Distinct values per field so a from/to or subject/body swap (the shape
		// of the C-08 bug) fails this test rather than sliding through.
		var gotBody sgPayload
		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			must.NoError(t, json.NewDecoder(req.Body).Decode(&gotBody))
			res.WriteHeader(http.StatusAccepted)
		}))

		c, _ := newRecordingEmailer(t, &Config{APIToken: config.Secret(t.Name())}, ts.Client())
		c.client.BaseURL = ts.URL

		details := &email.OutboundEmailMessage{
			ToAddress:   "recipient@example.com",
			ToName:      "Recipient Name",
			FromAddress: "sender@example.com",
			FromName:    "Sender Name",
			Subject:     "the subject line",
			HTMLContent: "<p>the html body</p>",
			TextContent: "the text body",
		}
		must.NoError(t, sendError(c.SendEmail(t.Context(), details)))

		test.EqOp(t, details.FromName, gotBody.From.Name)
		test.EqOp(t, details.FromAddress, gotBody.From.Email)
		test.EqOp(t, details.Subject, gotBody.Subject)

		must.SliceLen(t, 1, gotBody.Personalizations)
		must.SliceLen(t, 1, gotBody.Personalizations[0].To)
		test.EqOp(t, details.ToName, gotBody.Personalizations[0].To[0].Name)
		test.EqOp(t, details.ToAddress, gotBody.Personalizations[0].To[0].Email)

		var html string
		for _, ct := range gotBody.Content {
			if ct.Type == "text/html" {
				html = ct.Value
			}
		}
		test.EqOp(t, details.HTMLContent, html)

		// SendGrid refuses a send whose plain text does not come first.
		must.SliceLen(t, 2, gotBody.Content)
		test.Eq(t, sgContent{Type: "text/plain", Value: details.TextContent}, gotBody.Content[0])
	})

	T.Run("sets Reply-To only when the message names one", func(t *testing.T) {
		t.Parallel()

		var gotBody sgPayload
		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			gotBody = sgPayload{}
			must.NoError(t, json.NewDecoder(req.Body).Decode(&gotBody))
			res.WriteHeader(http.StatusAccepted)
		}))

		c, _ := newRecordingEmailer(t, &Config{APIToken: config.Secret(t.Name())}, ts.Client())
		c.client.BaseURL = ts.URL

		details := &email.OutboundEmailMessage{
			ToAddress:      "recipient@example.com",
			FromAddress:    "sender@example.com",
			ReplyToAddress: "owner@example.com",
			ReplyToName:    "Owner",
			Subject:        "the subject line",
			HTMLContent:    "<p>the html body</p>",
		}
		must.NoError(t, sendError(c.SendEmail(t.Context(), details)))
		must.NotNil(t, gotBody.ReplyTo)
		test.EqOp(t, "owner@example.com", gotBody.ReplyTo.Email)
		test.EqOp(t, "Owner", gotBody.ReplyTo.Name)

		details.ReplyToAddress, details.ReplyToName = "", ""
		must.NoError(t, sendError(c.SendEmail(t.Context(), details)))
		test.Nil(t, gotBody.ReplyTo)
	})

	T.Run("with error executing request", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			time.Sleep(time.Hour)
		}))
		client := ts.Client()
		client.Timeout = time.Millisecond

		c, obs := newRecordingEmailer(t, &Config{APIToken: config.Secret(t.Name())}, client)
		c.client.BaseURL = ts.URL

		details := testEmailMessage(t)
		must.Error(t, sendError(c.SendEmail(t.Context(), details)))

		// Even though the send failed, the values must still have been observed.
		// This package records failures span-only via observability.PrepareError,
		// so op.Errors stays empty by design.
		obs.ObservedOperationWithData(t, map[string]any{
			keys.EmailToAddressKey: details.ToAddress,
		})
	})

	T.Run("with invalid response code", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			res.WriteHeader(http.StatusInternalServerError)
		}))

		c, obs := newRecordingEmailer(t, &Config{APIToken: config.Secret(t.Name())}, ts.Client())
		c.client.BaseURL = ts.URL

		details := testEmailMessage(t)
		must.Error(t, sendError(c.SendEmail(t.Context(), details)))

		obs.ObservedOperationWithData(t, map[string]any{
			keys.EmailToAddressKey: details.ToAddress,
		})
	})
}

// sendError is the error half of a SendEmail call.
func sendError(_ *email.Receipt, err error) error { return err }
