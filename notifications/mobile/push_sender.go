package mobile

import (
	"context"
	"time"
)

// Platform names the push service a device token belongs to.
type Platform string

const (
	// PlatformIOS is delivered through APNs.
	PlatformIOS Platform = "ios"
	// PlatformAndroid is delivered through FCM.
	PlatformAndroid Platform = "android"
)

// Message is one push notification. Every field but Title and Body is optional,
// and an unset one leaves the provider's own default in place.
type Message struct {
	// Badge sets the number on the iOS app icon; zero clears it. FCM has no
	// equivalent, so the Android path logs it and drops it.
	Badge *int
	// Data is handed to the app alongside the notification, for deep links and the
	// like. On iOS its entries sit beside "aps" at the top level of the payload,
	// so a key named "aps" is an error there. FCM refuses its own reserved keys,
	// among them "from" and anything starting with "google.".
	Data map[string]string
	// Title is the notification's heading.
	Title string
	// Body is the notification's text.
	Body string
	// CollapseKey groups notifications: a later one replaces an earlier one that
	// carries the same key. APNs allows at most 64 bytes.
	CollapseKey string
	// Sound names the sound to play: a file in the app bundle on iOS, a resource
	// on Android, or "default" on either. Unset sends no sound to APNs, which
	// delivers silently.
	Sound string
	// TTL is how long the provider keeps trying to reach an offline device. A
	// negative TTL is an error.
	TTL time.Duration
}

// PushNotificationSender sends push notifications to device tokens.
// Implementations route by platform: APNs for PlatformIOS, FCM for PlatformAndroid.
type PushNotificationSender interface {
	// SendPush sends a push notification to a single device token.
	SendPush(ctx context.Context, platform Platform, token string, msg *Message) error
}
