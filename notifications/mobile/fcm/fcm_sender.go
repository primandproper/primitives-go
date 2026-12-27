package fcm

import (
	"context"
	"os"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/notifications/mobile"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	firebase "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/messaging"
	validation "github.com/go-ozzo/ozzo-validation/v4"
	"google.golang.org/api/option"
)

const (
	o11yName = "android_notif_sender"
)

// Config holds FCM configuration.
//
// An entirely empty Config is a valid one: it asks for Application Default
// Credentials, which is the normal way to run on GCP. Selecting FCM is what
// turns Android push on, not the presence of anything in here — which is why the
// validation below constrains nothing and exists so that a Config nested in a
// larger one is validated like every other node in the tree.
type Config struct {
	// CredentialsPath is the path to the Firebase service account JSON file.
	// If empty, Application Default Credentials (ADC) are used.
	CredentialsPath string `env:"CREDENTIALS_PATH" json:"credentialsPath,omitempty" yaml:"credentialsPath,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, cfg)
}

var _ mobile.FCMSender = (*Sender)(nil)

// Sender sends push notifications to Android devices via FCM.
type Sender struct {
	client       *messaging.Client
	o11y         observability.Observer
	sendCounter  metrics.Int64Counter
	errorCounter metrics.Int64Counter
}

// NewSender creates an FCM sender from config.
func NewSender(ctx context.Context, cfg *Config, opts ...Option) (*Sender, error) {
	if cfg == nil {
		return nil, errors.Wrap(errors.ErrNilInputParameter, "fcm: config is required")
	}

	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "fcm: validating config")
	}

	o := newOptions(opts)

	var clientOpts []option.ClientOption
	if cfg.CredentialsPath != "" {
		creds, err := os.ReadFile(cfg.CredentialsPath)
		if err != nil {
			return nil, errors.Wrap(err, "fcm: credentials file not found")
		}
		clientOpts = append(clientOpts, option.WithAuthCredentialsJSON(option.ServiceAccount, creds))
	}
	// If CredentialsPath is empty, Application Default Credentials (ADC) are used.

	app, err := firebase.NewApp(ctx, nil, clientOpts...)
	if err != nil {
		return nil, errors.Wrap(err, "fcm: initializing app")
	}

	client, err := app.Messaging(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "fcm: creating messaging client")
	}

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	sendCounter, err := mp.NewInt64Counter(o11yName + "_sends")
	if err != nil {
		return nil, errors.Wrap(err, "fcm: creating send counter")
	}

	errorCounter, err := mp.NewInt64Counter(o11yName + "_errors")
	if err != nil {
		return nil, errors.Wrap(err, "fcm: creating error counter")
	}

	return &Sender{
		client:       client,
		o11y:         observability.NewObserver(o11yName, o.logger, o.tracerProvider),
		sendCounter:  sendCounter,
		errorCounter: errorCounter,
	}, nil
}

// Send sends a push notification to a single device token.
func (s *Sender) Send(ctx context.Context, deviceToken string, msg *mobile.Message) error {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	if msg == nil {
		return op.Error(errors.ErrNilInputParameter, "fcm: message is required")
	}

	// The length and not the text, which is often something a user wrote.
	op.Set(keys.NotificationTitleLengthKey, len(msg.Title))

	if msg.Badge != nil {
		// Android has no standard OS-level badge in an FCM notification, so Badge is
		// dropped here. Log it rather than silently discarding.
		op.Logger().WithValue("badge", *msg.Badge).Info("dropping Badge: unsupported by FCM")
	}

	messageID, err := s.client.Send(ctx, buildMessage(deviceToken, msg))
	if err != nil {
		s.errorCounter.Add(ctx, 1)

		return op.Error(markDeadToken(err, tokenIsDead(err)), "sending fcm message")
	}

	op.Set("fcm.message_id", messageID)

	s.sendCounter.Add(ctx, 1)
	return nil
}

// buildMessage translates a message into the request FCM takes. A negative TTL
// passes through, because the SDK refuses it.
func buildMessage(deviceToken string, msg *mobile.Message) *messaging.Message {
	out := &messaging.Message{
		Token: deviceToken,
		Data:  msg.Data,
		Notification: &messaging.Notification{
			Title: msg.Title,
			Body:  msg.Body,
		},
	}

	if msg.CollapseKey == "" && msg.TTL == 0 && msg.Sound == "" {
		return out
	}

	out.Android = &messaging.AndroidConfig{CollapseKey: msg.CollapseKey}
	if msg.TTL != 0 {
		out.Android.TTL = &msg.TTL
	}
	if msg.Sound != "" {
		out.Android.Notification = &messaging.AndroidNotification{Sound: msg.Sound}
	}

	return out
}

// tokenIsDead reports whether an FCM failure means the registration token will
// never accept another notification.
//
// Two of the SDK's classifications rather than every 4xx, and the line is
// drawn where the token is what Firebase is refusing, not the request around it.
//
//   - UNREGISTERED: the app is gone from the device, or the token was reissued.
//   - SENDER_ID_MISMATCH: the token was minted for a different Firebase project.
//     It will never work here, whatever it does for whoever owns that project.
//
// INVALID_ARGUMENT is deliberately not among them, and it is the one worth
// naming. Firebase reports it for a malformed token and for a malformed message
// alike, so treating it as fatal to the token would empty a registry the first
// time somebody shipped a notification with a bad payload — every send would
// fail, and every token would be classified dead on the way past.
func tokenIsDead(err error) bool {
	return messaging.IsUnregistered(err) || messaging.IsSenderIDMismatch(err)
}

// markDeadToken marks a send failure with the sentinel a registry prunes on,
// leaving it alone when the token is not what Firebase refused.
//
// Joined rather than replaced, so the SDK's error stays in the chain and still
// says which of the two happened. The SDK's own checks do not unwrap: give
// messaging.IsUnregistered the joined SDK error, not the error Send returned.
func markDeadToken(err error, dead bool) error {
	if err == nil || !dead {
		return err
	}

	return errors.Join(mobile.ErrTokenInvalid, err)
}
