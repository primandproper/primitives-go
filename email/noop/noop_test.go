package noop

import (
	"context"
	"testing"

	"github.com/primandproper/primitives-go/v3/email"

	"github.com/shoenig/test"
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

		err := e.SendEmail(context.Background(), &email.OutboundEmailMessage{
			ToAddress:   "test@example.com",
			Subject:     "Test",
			HTMLContent: "<p>hello</p>",
		})
		test.NoError(t, err)
	})

	T.Run("with nil message", func(t *testing.T) {
		t.Parallel()

		e := NewEmailer()

		test.NoError(t, e.SendEmail(context.Background(), nil))
	})
}
