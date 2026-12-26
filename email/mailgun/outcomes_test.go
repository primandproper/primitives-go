package mailgun

import (
	"net/http"
	"net/http/httptest"
	"testing"

	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/email"

	"github.com/mailgun/mailgun-go/v4"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestEmailer_SendEmail_IncompleteMessageIsNotAFailure(T *testing.T) {
	T.Parallel()

	for name, clearFields := range map[string]func(*email.OutboundEmailMessage){
		"without content":  func(m *email.OutboundEmailMessage) { m.HTMLContent = "" },
		"without a sender": func(m *email.OutboundEmailMessage) { m.FromName, m.FromAddress = "", "" },
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("the message should not have been sent")
			}))
			t.Cleanup(ts.Close)

			cb := &circuitbreakingmock.CircuitBreakerMock{
				CannotProceedFunc: func() bool { return false },
				SucceededFunc:     func() {},
				FailedFunc:        func() {},
			}

			e, err := NewMailgunEmailer(&Config{PrivateAPIKey: config.Secret(t.Name()), Domain: exampleDomain}, ts.Client(), cb)
			must.NoError(t, err)
			e.client.SetAPIBase(ts.URL + "/v3")

			details := testEmailMessage(t)
			clearFields(details)

			must.ErrorIs(t, e.SendEmail(t.Context(), details), mailgun.ErrInvalidMessage)
			test.SliceLen(t, 1, cb.SucceededCalls())
			test.SliceLen(t, 0, cb.FailedCalls())
		})
	}
}
