package apns

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/notifications/mobile"
	"github.com/primandproper/primitives-go/v3/notifications/mobile/internal/pushfeedback"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/sideshow/apns2"
	"go.opentelemetry.io/otel/metric"
)

// TestTokenIsDead is the line between a token to delete and a configuration to
// fix, and it is worth pinning because both sides are 4xx responses from Apple.
//
// Widening it is how a registry gets emptied: BadDeviceToken is the answer for
// every token a sender holds when it is pointed at the wrong gateway, so
// classifying it as fatal to the token would unregister every handset in the
// deployment on the first bad deploy.
func TestTokenIsDead(T *testing.T) {
	T.Parallel()

	T.Run("the token is what Apple is refusing", func(t *testing.T) {
		t.Parallel()

		for _, reason := range []string{
			apns2.ReasonUnregistered,
			apns2.ReasonExpiredToken,
		} {
			test.True(t, tokenIsDead(reason), test.Sprintf("%q", reason))
		}
	})

	T.Run("the request around it is not the token", func(t *testing.T) {
		t.Parallel()

		for _, reason := range []string{
			"",
			apns2.ReasonBadDeviceToken,
			apns2.ReasonDeviceTokenNotForTopic,
			apns2.ReasonBadTopic,
			apns2.ReasonBadPriority,
			apns2.ReasonPayloadTooLarge,
			apns2.ReasonTooManyRequests,
			apns2.ReasonInternalServerError,
			apns2.ReasonExpiredProviderToken,
		} {
			test.False(t, tokenIsDead(reason), test.Sprintf("%q", reason))
		}
	})
}

// TestSend_MalformedTokenIsInvalid pins the client-side half of the same
// classification. A value that is not an APNs token will never become one, so a
// registry holding it should drop it on the signal it drops a retired token —
// and this is the one rejection that never reaches Apple.
func TestSend_MalformedTokenIsInvalid(t *testing.T) {
	t.Parallel()

	s := &Sender{o11y: observability.NewObserver(o11yName, nil, nil)}

	err := s.Send(t.Context(), "not-a-token", "title", "body", nil)
	test.ErrorIs(t, err, pushfeedback.ErrTokenInvalid)
}

// countingInvalidator is the registry half of the feedback loop.
type countingInvalidator struct {
	tokens []string
}

func (c *countingInvalidator) InvalidateDeviceToken(_ context.Context, _, token string) error {
	c.tokens = append(c.tokens, token)

	return nil
}

// TestSend_RejectionReachesInvalidator runs Apple's answer through the sender
// that prunes on it, because what matters is whether the row is deleted.
func TestSend_RejectionReachesInvalidator(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		reason     string
		status     int
		pruned     int
		mismatches int
	}{
		{reason: apns2.ReasonUnregistered, status: http.StatusGone, pruned: 1},
		{reason: apns2.ReasonExpiredToken, status: http.StatusGone, pruned: 1},
		{reason: apns2.ReasonBadDeviceToken, status: http.StatusBadRequest, mismatches: 1},
		{reason: apns2.ReasonDeviceTokenNotForTopic, status: http.StatusBadRequest, mismatches: 1},
		{reason: apns2.ReasonBadTopic, status: http.StatusBadRequest},
	} {
		T.Run(tc.reason, func(t *testing.T) {
			t.Parallel()

			sender, _ := createTestSenderWithTransport(t, func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tc.status,
					Body:       io.NopCloser(strings.NewReader(`{"reason":"` + tc.reason + `"}`)),
				}, nil
			})

			var reasons []string
			sender.mismatchCounter = &metricsmock.Int64CounterMock{
				AddFunc: func(_ context.Context, incr int64, opts ...metric.AddOption) {
					test.EqOp(t, int64(1), incr)

					attrs := metric.NewAddConfig(opts).Attributes()
					reason, _ := attrs.Value(keys.ReasonKey)
					reasons = append(reasons, reason.AsString())
				},
			}

			invalidator := &countingInvalidator{}
			push := mobile.NewMultiPlatformPushSender(sender, nil, mobile.WithTokenInvalidator(invalidator))

			err := push.SendPush(t.Context(), "ios", validDeviceToken, mobile.PushMessage{Title: "t", Body: "b"})
			must.Error(t, err)
			test.StrContains(t, err.Error(), tc.reason)
			test.EqOp(t, tc.pruned == 1, errors.Is(err, mobile.ErrTokenInvalid))

			must.SliceLen(t, tc.pruned, invalidator.tokens)
			must.SliceLen(t, tc.mismatches, reasons)

			for _, token := range invalidator.tokens {
				test.EqOp(t, validDeviceToken, token)
			}

			for _, reason := range reasons {
				test.EqOp(t, tc.reason, reason)
			}
		})
	}
}
