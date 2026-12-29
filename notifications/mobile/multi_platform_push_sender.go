package mobile

import (
	"context"
	"errors"
	"strings"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/nilcheck"
	"github.com/primandproper/primitives-go/v3/observability"
)

// ErrPlatformNotSupported is returned when attempting to send to a platform
// that has no configured sender (e.g., iOS token but APNs not configured).
var ErrPlatformNotSupported = platformerrors.New("push notifications not configured for this platform")

const o11yName = "mobile_push_sender"

type (
	// APNsSender delivers one notification to an iOS device.
	//
	// It is an interface, not *apns.Sender, so this type has a seam: depending on
	// the concrete struct meant there was no way to test the routing here without
	// a real APNs connection, and no way for a consumer to substitute anything.
	APNsSender interface {
		Send(ctx context.Context, deviceToken string, msg *Message) error
	}

	// FCMSender delivers one notification to an Android device.
	FCMSender interface {
		Send(ctx context.Context, deviceToken string, msg *Message) error
	}
)

// MultiPlatformPushSender routes push notifications to APNs (iOS) or FCM (Android).
type MultiPlatformPushSender struct {
	o11y             observability.Observer
	apnsSender       APNsSender
	fcmSender        FCMSender
	tokenInvalidator TokenInvalidator
}

// NewMultiPlatformPushSender creates a sender that routes by platform.
//
// Either sender may be nil, in which case that platform reports
// ErrPlatformNotSupported rather than silently succeeding.
func NewMultiPlatformPushSender(
	apnsSender APNsSender,
	fcmSender FCMSender,
	opts ...Option,
) *MultiPlatformPushSender {
	o := newOptions(opts)

	return &MultiPlatformPushSender{
		apnsSender:       apnsSender,
		fcmSender:        fcmSender,
		tokenInvalidator: o.tokenInvalidator,
		o11y:             observability.NewObserver(o11yName, o.logger, o.tracerProvider),
	}
}

// TokenInvalidator returns the registry this sender prunes dead tokens from, or
// nil when the feedback loop is open.
//
// It is exported because the unwired state is this package's quietest failure.
// A sender with no invalidator behaves identically to one that has it right up
// until a provider rejects a token, and then keeps addressing pushes to a
// handset that no longer exists — indefinitely, while every send reports an
// error nobody connects to a row anybody could delete. Nothing about the
// sender's shape says which of the two a deployment built. This is how a boot
// log or a health check answers that at startup, instead of the metrics
// answering it six weeks later.
func (s *MultiPlatformPushSender) TokenInvalidator() TokenInvalidator { return s.tokenInvalidator }

// SendPush sends a push notification to a single device token, routing by platform.
// The platform is matched without regard to case or surrounding space.
func (s *MultiPlatformPushSender) SendPush(ctx context.Context, platform Platform, token string, msg *Message) error {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	platform = Platform(strings.ToLower(strings.TrimSpace(string(platform))))
	op.Set("platform", string(platform))

	if msg == nil {
		return op.Error(platformerrors.ErrNilInputParameter, "sending push notification")
	}

	// The senders are interfaces so this type has a testable seam, and the config
	// path builds `var s *apns.Sender` and passes it unset when that platform is
	// not configured, which a plain `== nil` misses.
	switch platform {
	case PlatformIOS:
		if nilcheck.IsNil(s.apnsSender) {
			return op.Error(ErrPlatformNotSupported, "sending apns notification")
		}
		return s.reportInvalid(ctx, op, platform, token,
			s.apnsSender.Send(ctx, token, msg))
	case PlatformAndroid:
		if nilcheck.IsNil(s.fcmSender) {
			return op.Error(ErrPlatformNotSupported, "sending fcm notification")
		}
		return s.reportInvalid(ctx, op, platform, token,
			s.fcmSender.Send(ctx, token, msg))
	default:
		return op.Error(platformerrors.Newf("unknown platform %q", platform), "sending apns notification")
	}
}

// reportInvalid passes a send's outcome through, telling the invalidator first
// when the provider said the token is permanently dead.
//
// The send's error is what comes back either way. A caller asked whether the
// push arrived, and it did not; whether the registry has since been tidied is a
// different fact and not one that should turn a failed send into a successful
// one, or a successful prune into a second error to handle.
//
// A failing invalidator is logged and swallowed for the same reason. The push
// has already failed, the token is already known dead, and the worst outcome
// available here is replacing that diagnosis with "the database was busy" —
// which is what returning the prune's error would do. The row survives, the next
// send classifies it again, and the log says the prune did not take.
func (s *MultiPlatformPushSender) reportInvalid(
	ctx context.Context,
	op observability.Operation,
	platform Platform,
	token string,
	err error,
) error {
	if err == nil || s.tokenInvalidator == nil || !errors.Is(err, ErrTokenInvalid) {
		return err
	}

	op.Set("token_invalidated", true)

	if invalidateErr := s.tokenInvalidator.InvalidateDeviceToken(ctx, string(platform), token); invalidateErr != nil {
		op.Acknowledge(invalidateErr, "pruning the device token the provider rejected")
	}

	return err
}
