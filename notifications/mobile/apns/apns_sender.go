package apns

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/charset"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/notifications/mobile"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	validation "github.com/go-ozzo/ozzo-validation/v4"
	"github.com/sideshow/apns2"
	"github.com/sideshow/apns2/payload"
	"github.com/sideshow/apns2/token"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// apnsDeviceToken is a 64-character hex string, which is how APNs spells the
// 32-byte token. Either case: the token is minted by the device and arrives as
// it was given, so rejecting one for its case would refuse a value that is not
// wrong.
var apnsDeviceToken = charset.New(charset.HexDigits, charset.WithExactLength(64))

const (
	// EnvironmentProduction selects Apple's production gateway, which accepts
	// tokens minted by App Store and TestFlight builds.
	EnvironmentProduction = "production"
	// EnvironmentSandbox selects Apple's development gateway, which accepts
	// tokens minted by development builds.
	EnvironmentSandbox = "sandbox"

	o11yName = "ios_notif_sender"

	// reservedDataKey is the payload entry Apple's own fields live under.
	reservedDataKey = "aps"
)

// Config holds APNs configuration.
//
// It carries its own env tags and validation, rather than being filled in field
// by field from a parallel struct in the config subpackage. The parallel one was
// where the env tags and the validation lived, so this — the struct a caller
// building a Sender by hand actually writes — was the one with neither, and a
// field added here reached a deployment's environment only if somebody
// remembered to add it in two places.
//
// AuthKeyPath is the .p8 signing key downloaded from Apple, KeyID identifies it,
// TeamID is the Apple Developer team it belongs to, and BundleID is the app's
// bundle identifier — which is also the APNs topic. Environment names the gateway
// to send through, EnvironmentProduction or EnvironmentSandbox. It is required
// and has no default: each gateway refuses the other's tokens, so a guess here
// would be wrong for every device at once.
type Config struct {
	AuthKeyPath string `env:"AUTH_KEY_PATH" json:"authKeyPath,omitempty" yaml:"authKeyPath,omitempty"`
	KeyID       string `env:"KEY_ID"        json:"keyID,omitempty"       yaml:"keyID,omitempty"`
	TeamID      string `env:"TEAM_ID"       json:"teamID,omitempty"      yaml:"teamID,omitempty"`
	BundleID    string `env:"BUNDLE_ID"     json:"bundleID,omitempty"    yaml:"bundleID,omitempty"`
	Environment string `env:"ENVIRONMENT"   json:"environment,omitempty" yaml:"environment,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config. APNs has no ambient-credential
// equivalent of FCM's Application Default Credentials, so every one of these has
// to be supplied.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, cfg,
		validation.Field(&cfg.AuthKeyPath, validation.Required),
		validation.Field(&cfg.KeyID, validation.Required),
		validation.Field(&cfg.TeamID, validation.Required),
		validation.Field(&cfg.BundleID, validation.Required),
		validation.Field(&cfg.Environment, validation.Required, validation.In(EnvironmentProduction, EnvironmentSandbox)),
	)
}

var _ mobile.APNsSender = (*Sender)(nil)

// Sender sends push notifications to iOS devices via APNs.
type Sender struct {
	o11y            observability.Observer
	client          *apns2.Client
	sendCounter     metrics.Int64Counter
	errorCounter    metrics.Int64Counter
	mismatchCounter metrics.Int64Counter
	topic           string
}

// NewSender creates an APNs sender from config.
//
// It takes a context so it can validate through the config's own rules rather
// than repeating the required-field list here, which is the FCM sibling's
// signature as well.
func NewSender(ctx context.Context, cfg *Config, opts ...Option) (*Sender, error) {
	if cfg == nil {
		return nil, errors.Wrap(errors.ErrNilInputParameter, "apns: config is required")
	}

	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "apns: validating config")
	}

	o := newOptions(opts)

	authKey, err := token.AuthKeyFromFile(cfg.AuthKeyPath)
	if err != nil {
		return nil, errors.Wrap(err, "apns: loading auth key")
	}

	t := &token.Token{
		AuthKey: authKey,
		KeyID:   cfg.KeyID,
		TeamID:  cfg.TeamID,
	}
	if _, err = t.Generate(); err != nil {
		return nil, errors.Wrap(err, "apns: generating token")
	}

	client := apns2.NewTokenClient(t)
	if cfg.Environment == EnvironmentProduction {
		client = client.Production()
	} else {
		client = client.Development()
	}

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	sendCounter, err := mp.NewInt64Counter(o11yName + "_sends")
	if err != nil {
		return nil, errors.Wrap(err, "apns: creating send counter")
	}

	errorCounter, err := mp.NewInt64Counter(o11yName + "_errors")
	if err != nil {
		return nil, errors.Wrap(err, "apns: creating error counter")
	}

	mismatchCounter, err := mp.NewInt64Counter(o11yName + "_token_mismatches")
	if err != nil {
		return nil, errors.Wrap(err, "apns: creating token mismatch counter")
	}

	return &Sender{
		client:          client,
		topic:           cfg.BundleID,
		o11y:            observability.NewObserver(o11yName, o.logger, o.tracerProvider),
		sendCounter:     sendCounter,
		errorCounter:    errorCounter,
		mismatchCounter: mismatchCounter,
	}, nil
}

// Send sends a push notification to a single device token.
// The device token must be a 64-character hex string (APNs format).
func (s *Sender) Send(ctx context.Context, deviceToken string, msg *mobile.Message) error {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	if msg == nil {
		return op.Error(errors.ErrNilInputParameter, "apns: message is required")
	}

	// The length and not the text, which is often something a user wrote.
	op.Set(keys.NotificationTitleLengthKey, len(msg.Title))

	if !apnsDeviceToken.Valid(deviceToken) {
		// Classified as invalid rather than merely rejected: a value that is not
		// an APNs token will never become one, so a registry holding it should
		// drop it on the same signal it drops a token Apple has retired.
		return op.Error(errors.Wrapf(mobile.ErrTokenInvalid,
			"apns: invalid device token format (expected 64 hex chars, got len %d)", len(deviceToken)),
			"validating device token")
	}

	n, err := s.buildNotification(deviceToken, msg)
	if err != nil {
		return op.Error(err, "building apns notification")
	}

	res, err := s.client.PushWithContext(ctx, n)
	if err != nil {
		s.errorCounter.Add(ctx, 1)
		// The rejection path below goes through op.Error and this one used to
		// return a bare wrap, so the transport failures — the ones where APNs was
		// unreachable rather than unhappy — were the failures that left a green
		// span. The FCM sibling reports its equivalent through op.Error.
		return op.Error(err, "apns: push failed")
	}

	if !res.Sent() {
		s.errorCounter.Add(ctx, 1)
		err = errors.Newf("apns: %s (status %d)", res.Reason, res.StatusCode)

		switch {
		case tokenIsDead(res.Reason):
			err = errors.Wrapf(mobile.ErrTokenInvalid, "apns: %s (status %d)", res.Reason, res.StatusCode)
		case tokenIsMismatched(res.Reason):
			s.mismatchCounter.Add(ctx, 1, metric.WithAttributes(attribute.String(keys.ReasonKey, res.Reason)))
		}

		op.Set("statusCode", res.StatusCode).
			Set(keys.ReasonKey, res.Reason).
			Set("apnsID", res.ApnsID)

		return op.Error(err, "sending apns notification")
	}

	op.Set("apnsID", res.ApnsID)

	s.sendCounter.Add(ctx, 1)
	return nil
}

// buildNotification translates a message into the request APNs takes.
func (s *Sender) buildNotification(deviceToken string, msg *mobile.Message) (*apns2.Notification, error) {
	if msg.TTL < 0 {
		return nil, errors.Newf("apns: TTL must not be negative, got %s", msg.TTL)
	}

	p := payload.NewPayload().
		AlertTitle(msg.Title).
		AlertBody(msg.Body)
	if msg.Badge != nil {
		p = p.Badge(*msg.Badge)
	}
	if msg.Sound != "" {
		p = p.Sound(msg.Sound)
	}
	for key, value := range msg.Data {
		// Custom data shares the payload's top level with Apple's own dictionary,
		// so this key would replace the alert rather than travel beside it.
		if key == reservedDataKey {
			return nil, errors.Newf("apns: data key %q is reserved by Apple", key)
		}
		p = p.Custom(key, value)
	}

	n := &apns2.Notification{
		DeviceToken: deviceToken,
		Topic:       s.topic,
		Payload:     p,
		Priority:    apns2.PriorityHigh,
		CollapseID:  msg.CollapseKey,
	}
	if msg.TTL > 0 {
		n.Expiration = time.Now().Add(msg.TTL)
	}

	return n, nil
}

// tokenIsDead reports whether an APNs rejection reason means the device token
// will never accept another notification, which is what lets a registry delete it.
//
// Only Unregistered and ExpiredToken qualify: Apple's two spellings of "the app
// is gone from this device", both answered with a 410. They are facts about one
// token. Every other reason can be this sender's misconfiguration, and so the
// answer for every token it holds; deleting on one of those would empty the
// registry, and a deleted token only comes back when its user next opens the app.
// BadDeviceToken and DeviceTokenNotForTopic look like exceptions and are not: see
// tokenIsMismatched.
func tokenIsDead(reason string) bool {
	switch reason {
	case apns2.ReasonUnregistered, apns2.ReasonExpiredToken:
		return true
	default:
		return false
	}
}

// tokenIsMismatched reports whether APNs refused the token for this sender's
// gateway or topic, which it may accept from a correctly configured one.
//
//   - BadDeviceToken: what the sandbox gateway says of every production token,
//     and the reverse, so what a wrong Config.Environment produces.
//   - DeviceTokenNotForTopic: the token belongs to another app, so what a wrong
//     Config.BundleID produces.
//
// Either can also be one bad token, and a single response does not say which. A
// spike does, so these are counted apart from other failures and delete nothing:
// the rows are usable again as soon as the setting is fixed.
func tokenIsMismatched(reason string) bool {
	switch reason {
	case apns2.ReasonBadDeviceToken, apns2.ReasonDeviceTokenNotForTopic:
		return true
	default:
		return false
	}
}
