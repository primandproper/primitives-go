package ses

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/primandproper/primitives-go/v3/email"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type mockSESClient struct {
	err       error
	input     *Message
	messageID string
}

func (m *mockSESClient) SendEmail(_ context.Context, msg *Message) (string, error) {
	m.input = msg
	if m.err != nil {
		return "", m.err
	}

	return m.messageID, nil
}

// newRecordingEmailer builds an Emailer with a RecordingObserver swapped in, so a
// test can both drive SendEmail and assert which fields it observed.
func newRecordingEmailer(t *testing.T, cfg *Config, sesClient SendEmailAPI) (*Emailer, *observability.RecordingObserver) {
	t.Helper()

	e, err := NewSESEmailer(t.Context(), cfg, nil, WithClient(sesClient))
	must.NoError(t, err)
	must.NotNil(t, e)

	obs := observability.NewRecordingObserver()
	e.o11y = obs

	return e, obs
}

func TestNewSESEmailer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Region: "us-east-1"}
		mock := &mockSESClient{}

		client, err := NewSESEmailer(t.Context(), cfg, nil, WithClient(mock))
		must.NoError(t, err)
		must.NotNil(t, client)
	})

	T.Run("with nil config", func(t *testing.T) {
		t.Parallel()

		client, err := NewSESEmailer(t.Context(), nil, nil, WithClient(&mockSESClient{}))
		must.Error(t, err)
		test.Nil(t, client)
		test.ErrorIs(t, err, ErrNilConfig)
	})

	T.Run("with empty region", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		client, err := NewSESEmailer(t.Context(), cfg, nil, WithClient(&mockSESClient{}))
		must.Error(t, err)
		test.Nil(t, client)
		test.ErrorIs(t, err, ErrEmptyRegion)
	})

	T.Run("with nil HTTP client and nil SES client", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Region: "us-east-1"}

		client, err := NewSESEmailer(t.Context(), cfg, nil)
		must.Error(t, err)
		test.Nil(t, client)
		test.ErrorIs(t, err, ErrNilHTTPClient)
	})

	T.Run("with HTTP client and nil SES client", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Region: "us-east-1"}

		client, err := NewSESEmailer(t.Context(), cfg, &http.Client{})
		must.NoError(t, err)
		must.NotNil(t, client)

		_, isSDKClient := client.client.(*sdkClient)
		test.True(t, isSDKClient)
	})
}

func TestEmailer_SendEmail(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		mock := &mockSESClient{messageID: "message-id"}
		cfg := &Config{Region: "us-east-1"}

		e, obs := newRecordingEmailer(t, cfg, mock)

		details := &email.OutboundEmailMessage{
			ToAddress:   "to@example.com",
			ToName:      t.Name(),
			FromAddress: "from@example.com",
			FromName:    t.Name(),
			Subject:     t.Name(),
			HTMLContent: t.Name(),
		}

		must.NoError(t, sendError(e.SendEmail(t.Context(), details)))

		obs.ObservedOperationWithData(t, map[string]any{
			keys.EmailSubjectKey:   details.Subject,
			keys.EmailToAddressKey: details.ToAddress,
			"email.message_id":     "message-id",
		})
	})

	T.Run("sends the correct request shape", func(t *testing.T) {
		t.Parallel()

		mock := &mockSESClient{}
		cfg := &Config{Region: "us-east-1"}

		e, _ := newRecordingEmailer(t, cfg, mock)

		// Distinct values per field so a from/to or subject/body swap (the shape
		// of the C-08 bug) fails this test rather than sliding through.
		details := &email.OutboundEmailMessage{
			ToAddress:   "recipient@example.com",
			ToName:      "Recipient Name",
			FromAddress: "sender@example.com",
			FromName:    "Sender Name",
			Subject:     "the subject line",
			HTMLContent: "<p>the html body</p>",
			TextContent: "the text body",
		}
		must.NoError(t, sendError(e.SendEmail(t.Context(), details)))

		must.NotNil(t, mock.input)
		test.EqOp(t, `"Sender Name" <sender@example.com>`, mock.input.From)

		must.SliceLen(t, 1, mock.input.To)
		test.EqOp(t, `"Recipient Name" <recipient@example.com>`, mock.input.To[0])

		test.EqOp(t, details.Subject, mock.input.Subject)
		test.EqOp(t, details.HTMLContent, mock.input.HTMLBody)
		test.EqOp(t, details.TextContent, mock.input.TextBody)
	})

	T.Run("sets Reply-To only when the message names one", func(t *testing.T) {
		t.Parallel()

		mock := &mockSESClient{}
		e, _ := newRecordingEmailer(t, &Config{Region: "us-east-1"}, mock)

		details := &email.OutboundEmailMessage{
			ToAddress:      "recipient@example.com",
			FromAddress:    "sender@example.com",
			ReplyToAddress: "owner@example.com",
			ReplyToName:    "Owner, Studio",
			Subject:        "the subject line",
			HTMLContent:    "<p>the html body</p>",
		}
		must.NoError(t, sendError(e.SendEmail(t.Context(), details)))
		must.SliceLen(t, 1, mock.input.ReplyTo)
		test.EqOp(t, `"Owner, Studio" <owner@example.com>`, mock.input.ReplyTo[0])

		details.ReplyToAddress, details.ReplyToName = "", ""
		must.NoError(t, sendError(e.SendEmail(t.Context(), details)))
		test.SliceEmpty(t, mock.input.ReplyTo)
	})

	T.Run("without names", func(t *testing.T) {
		t.Parallel()

		mock := &mockSESClient{}
		cfg := &Config{Region: "us-east-1"}

		e, err := NewSESEmailer(t.Context(), cfg, nil, WithClient(mock))
		must.NoError(t, err)

		details := &email.OutboundEmailMessage{
			ToAddress:   "to@example.com",
			FromAddress: "from@example.com",
			Subject:     t.Name(),
			HTMLContent: t.Name(),
		}

		must.NoError(t, sendError(e.SendEmail(t.Context(), details)))
	})

	T.Run("with error from SES", func(t *testing.T) {
		t.Parallel()

		mock := &mockSESClient{err: errors.New("ses send error")}
		cfg := &Config{Region: "us-east-1"}

		e, obs := newRecordingEmailer(t, cfg, mock)

		details := &email.OutboundEmailMessage{
			ToAddress:   "to@example.com",
			ToName:      t.Name(),
			FromAddress: "from@example.com",
			FromName:    t.Name(),
			Subject:     t.Name(),
			HTMLContent: t.Name(),
		}

		must.Error(t, sendError(e.SendEmail(t.Context(), details)))

		// Even though the send failed, the values must still have been observed,
		// and the failure itself recorded on the operation.
		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.EmailSubjectKey:   details.Subject,
			keys.EmailToAddressKey: details.ToAddress,
		})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("with broken circuit breaker", func(t *testing.T) {
		t.Parallel()

		mock := &mockSESClient{}
		cfg := &Config{Region: "us-east-1"}

		e, err := NewSESEmailer(t.Context(), cfg, nil, WithClient(mock))
		must.NoError(t, err)

		e.circuitBreaker = &brokenCircuitBreaker{}

		details := &email.OutboundEmailMessage{
			ToAddress:   "to@example.com",
			ToName:      t.Name(),
			FromAddress: "from@example.com",
			FromName:    t.Name(),
			Subject:     t.Name(),
			HTMLContent: t.Name(),
		}

		err = sendError(e.SendEmail(t.Context(), details))
		must.Error(t, err)
	})
}

type brokenCircuitBreaker struct{}

func (*brokenCircuitBreaker) Failed()             {}
func (*brokenCircuitBreaker) Succeeded()          {}
func (*brokenCircuitBreaker) CanProceed() bool    { return false }
func (*brokenCircuitBreaker) CannotProceed() bool { return true }

// sendError is the error half of a SendEmail call.
func sendError(_ *email.Receipt, err error) error { return err }
