package mailjet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	"github.com/primandproper/primitives-go/v3/config"

	"github.com/mailjet/mailjet-apiv3-go/v4"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestMailjetEmailer_SendEmail_CallerCancellationIsNotAFailure(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(ts.Close)

	cb := &circuitbreakingmock.CircuitBreakerMock{
		CannotProceedFunc: func() bool { return false },
		SucceededFunc:     func() {},
		FailedFunc:        func() {},
	}

	e, err := NewMailjetEmailer(&Config{SecretKey: config.Secret(t.Name()), APIKey: config.Secret(t.Name())}, ts.Client(), WithCircuitBreaker(cb))
	must.NoError(t, err)
	e.client.(*mailjet.Client).SetBaseURL(ts.URL + "/")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	must.Error(t, sendError(e.SendEmail(ctx, testEmailMessage(t))))
	test.SliceLen(t, 1, cb.SucceededCalls())
	test.SliceLen(t, 0, cb.FailedCalls())
}
