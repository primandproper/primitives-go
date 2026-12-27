package fcm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/notifications/mobile"

	"firebase.google.com/go/v4/messaging"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// errArbitrary stands in for a send that failed for a reason the token has
// nothing to do with.
var errArbitrary = platformerrors.New("the provider is unreachable")

// TestTokenIsDead covers everything that is not one of the SDK's two token
// classifications, the direction with the expensive failure. Over-classifying is how a
// registry gets emptied — INVALID_ARGUMENT is Firebase's answer for a malformed
// payload as well as a malformed token, so treating it as fatal would
// unregister every handset in the deployment the first time somebody shipped a
// bad message.
func TestTokenIsDead(T *testing.T) {
	T.Parallel()

	T.Run("an ordinary failure is not a dead token", func(t *testing.T) {
		t.Parallel()

		test.False(t, tokenIsDead(errArbitrary))
		test.False(t, tokenIsDead(platformerrors.Wrap(errArbitrary, "sending")))
		test.False(t, tokenIsDead(nil))
	})
}

// TestMarkDeadToken covers the marking alone. TestSender_Send_DeadToken runs a
// genuine UNREGISTERED through the whole send.
func TestMarkDeadToken(T *testing.T) {
	T.Parallel()

	T.Run("a classified failure is marked", func(t *testing.T) {
		t.Parallel()

		err := markDeadToken(errArbitrary, true)

		test.ErrorIs(t, err, mobile.ErrTokenInvalid)

		// Joined, not flattened: the SDK's error is still in the chain.
		test.ErrorIs(t, err, errArbitrary)
	})

	T.Run("an unclassified failure is left alone", func(t *testing.T) {
		t.Parallel()

		err := markDeadToken(errArbitrary, false)

		test.ErrorIs(t, err, errArbitrary)
		test.False(t, errors.Is(err, mobile.ErrTokenInvalid))
	})

	T.Run("a successful send is left alone", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, markDeadToken(nil, true))
	})
}

// anyInChain reports whether check accepts any error err wraps. The SDK's checks
// type-assert the exact error they are given, so a caller has to unwrap to it.
func anyInChain(err error, check func(error) bool) bool {
	if err == nil {
		return false
	}
	if check(err) {
		return true
	}

	switch wrapped := err.(type) { //nolint:errorlint // this is the unwrapping
	case interface{ Unwrap() []error }:
		for _, inner := range wrapped.Unwrap() {
			if anyInChain(inner, check) {
				return true
			}
		}
	case interface{ Unwrap() error }:
		return anyInChain(wrapped.Unwrap(), check)
	}

	return false
}

type recordingInvalidator struct {
	tokens []string
}

func (r *recordingInvalidator) InvalidateDeviceToken(_ context.Context, _, token string) error {
	r.tokens = append(r.tokens, token)

	return nil
}

func TestSender_Send_DeadToken(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		check  func(error) bool
		code   string
		status int
		dead   bool
	}{
		{code: "UNREGISTERED", status: http.StatusNotFound, check: messaging.IsUnregistered, dead: true},
		{code: "SENDER_ID_MISMATCH", status: http.StatusForbidden, check: messaging.IsSenderIDMismatch, dead: true},
		{code: "INVALID_ARGUMENT", status: http.StatusBadRequest, check: messaging.IsInvalidArgument},
	} {
		T.Run(tc.code, func(t *testing.T) {
			t.Parallel()

			sender, _ := createTestFCMSenderWithTransport(t, func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tc.status,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"error":{"status":"` + tc.code + `","message":"refused","details":[` +
						`{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"` + tc.code + `"}]}}`)),
				}, nil
			})

			invalidator := &recordingInvalidator{}
			push := mobile.NewMultiPlatformPushSender(nil, sender, mobile.WithTokenInvalidator(invalidator))

			err := push.SendPush(t.Context(), mobile.PlatformAndroid, "device-token", &mobile.Message{Title: "t", Body: "b"})
			must.Error(t, err)
			test.EqOp(t, tc.dead, errors.Is(err, mobile.ErrTokenInvalid))
			test.True(t, anyInChain(err, tc.check))

			if tc.dead {
				test.Eq(t, []string{"device-token"}, invalidator.tokens)
			} else {
				test.SliceEmpty(t, invalidator.tokens)
			}
		})
	}
}
