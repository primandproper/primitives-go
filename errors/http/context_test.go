package http

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/primandproper/primitives-go/v3/database"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestContextErrorMapping(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		err    error
		name   string
		msg    string
		code   ErrorCode
		status int
	}{
		{name: "canceled", err: context.Canceled, code: ErrRequestCanceled, msg: "request canceled", status: 499},
		{name: "deadline exceeded", err: context.DeadlineExceeded, code: ErrRequestTimedOut, msg: "request timed out", status: http.StatusGatewayTimeout},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, err := range []error{tc.err, fmt.Errorf("querying users: %w", tc.err)} {
				status, body := ToAPIResponse(err)
				test.EqOp(t, tc.status, status)
				must.NotNil(t, body.Error)
				test.EqOp(t, tc.code, body.Error.Code)
				test.EqOp(t, tc.msg, body.Error.Message)
			}
		})
	}

	T.Run("a platform sentinel joined to a context error answers for itself", func(t *testing.T) {
		t.Parallel()

		code, _ := ToAPIError(platformerrors.Join(context.Canceled, database.ErrUserAlreadyExists))
		test.EqOp(t, ErrUserAlreadyExists, code)
	})

	T.Run("a registered sentinel joined to a context error answers for itself", func(t *testing.T) {
		t.Parallel()

		sentinel := platformerrors.New("http-context-test-error")
		RegisterHTTPErrorMapper(testHTTPMapper{err: sentinel, code: ErrResourceConflict, msg: "registered message"})

		for _, ctxErr := range []error{context.Canceled, context.DeadlineExceeded} {
			for _, err := range []error{
				platformerrors.Join(ctxErr, sentinel),
				fmt.Errorf("%w: %w", sentinel, ctxErr),
			} {
				status, body := ToAPIResponse(err)
				test.EqOp(t, http.StatusConflict, status)
				must.NotNil(t, body.Error)
				test.EqOp(t, ErrResourceConflict, body.Error.Code)
				test.EqOp(t, "registered message", body.Error.Message)
			}
		}
	})
}
