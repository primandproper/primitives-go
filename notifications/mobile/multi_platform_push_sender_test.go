package mobile

import (
	"testing"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// newRecordingSender builds a MultiPlatformPushSender with a RecordingObserver
// swapped in, so a test can both drive SendPush and assert which fields it observed.
func newRecordingSender(t *testing.T, apnsSender *stubAPNs, fcmSender *stubFCM) (*MultiPlatformPushSender, *observability.RecordingObserver) {
	t.Helper()

	s := NewMultiPlatformPushSender(apnsSender, fcmSender)
	must.NotNil(t, s)

	obs := observability.NewRecordingObserver()
	s.o11y = obs

	return s, obs
}

func TestMultiPlatformPushSender_SendPush(T *testing.T) {
	T.Parallel()

	ctx := T.Context()

	T.Run("ios returns ErrPlatformNotSupported when apnsSender nil", func(t *testing.T) {
		t.Parallel()

		sender, obs := newRecordingSender(t, nil, nil)
		err := sender.SendPush(ctx, "ios", "token", &Message{Title: "title", Body: "body"})
		test.Error(t, err)
		test.ErrorIs(t, err, ErrPlatformNotSupported)

		op := obs.ObservedOperationWithData(t, map[string]any{"platform": "ios"})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("android returns ErrPlatformNotSupported when fcmSender nil", func(t *testing.T) {
		t.Parallel()

		sender, obs := newRecordingSender(t, nil, nil)
		err := sender.SendPush(ctx, "android", "token", &Message{Title: "title", Body: "body"})
		test.Error(t, err)
		test.ErrorIs(t, err, ErrPlatformNotSupported)

		op := obs.ObservedOperationWithData(t, map[string]any{"platform": "android"})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("unknown platform returns error", func(t *testing.T) {
		t.Parallel()

		sender, obs := newRecordingSender(t, nil, nil)
		err := sender.SendPush(ctx, "unknown", "token", &Message{Title: "title", Body: "body"})
		test.Error(t, err)
		test.StrContains(t, err.Error(), "unknown platform")

		op := obs.ObservedOperationWithData(t, map[string]any{"platform": "unknown"})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("a nil message is refused", func(t *testing.T) {
		t.Parallel()

		stub := &stubAPNs{}
		err := NewMultiPlatformPushSender(stub, nil).SendPush(ctx, PlatformIOS, "token", nil)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
		test.EqOp(t, 0, stub.calls)
	})

	T.Run("hands the whole message to the platform's sender", func(t *testing.T) {
		t.Parallel()

		apnsStub, fcmStub := &stubAPNs{}, &stubFCM{}
		sender := NewMultiPlatformPushSender(apnsStub, fcmStub)

		iosMsg := &Message{Title: "ios", Data: map[string]string{"link": "app://a"}}
		must.NoError(t, sender.SendPush(ctx, PlatformIOS, "ios-token", iosMsg))

		androidMsg := &Message{Title: "android", Data: map[string]string{"link": "app://b"}}
		must.NoError(t, sender.SendPush(ctx, " Android ", "android-token", androidMsg))

		test.EqOp(t, 1, apnsStub.calls)
		test.EqOp(t, "ios-token", apnsStub.token)
		test.EqOp(t, iosMsg, apnsStub.msg)
		test.EqOp(t, 1, fcmStub.calls)
		test.EqOp(t, "android-token", fcmStub.token)
		test.EqOp(t, androidMsg, fcmStub.msg)
	})
}
