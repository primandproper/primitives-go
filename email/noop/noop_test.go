package noop

import (
	"context"
	"testing"

	"github.com/primandproper/primitives-go/v3/email"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestNewEmailer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		test.NotNil(t, NewEmailer())
	})
}

func TestEmailer_SendEmail(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		e := NewEmailer()

		receipt, err := e.SendEmail(context.Background(), &email.OutboundEmailMessage{
			ToAddress:   "test@example.com",
			Subject:     "Test",
			HTMLContent: "<p>hello</p>",
		})
		must.NoError(t, err)
		must.NotNil(t, receipt)
		test.EqOp(t, "", receipt.ProviderMessageID)
	})

	T.Run("with nil message", func(t *testing.T) {
		t.Parallel()

		e := NewEmailer()

		receipt, err := e.SendEmail(context.Background(), nil)
		must.NoError(t, err)
		test.NotNil(t, receipt)
	})
}
