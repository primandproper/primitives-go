/*
Package apns sends push notifications to iOS devices through Apple's APNs.

Choosing it commits a deployment to the whole of an Apple credential set, and
every part of it is required: the .p8 signing key as a file this process can
read, the key's ID, the Apple Developer team ID, the app's bundle ID, which
doubles as the APNs topic, and the environment to send through. There is no
ambient-credential path — nothing here corresponds to the fcm sibling's
Application Default Credentials, where an entirely empty config is valid.

The key is read and a token minted during construction, so an unreadable path or
a malformed key fails at startup rather than on the first send.

# Sandbox and production are different gateways

Config.Environment selects Apple's production host (EnvironmentProduction) or
its development one (EnvironmentSandbox). A device token minted against one
environment is rejected by the other, which is the usual cause of a deployment
that sends cleanly in staging and gets every notification refused in production.
There is no autodetection and no default: a config that does not name one fails
validation.

# What a notification can carry

Send carries every field of a mobile.Message and sends at high priority. Data
entries become custom keys beside "aps" in the payload, CollapseKey the
apns-collapse-id header, and TTL the apns-expiration header. Thread IDs and
mutable or content-available flags are not exposed. A caller needing any of them
needs a different path to APNs.

Device tokens are checked locally first — 64 hexadecimal characters, either case
— so a malformed token fails without a network call.

# Failures

APNs answers a rejected notification with a 200-level exchange and a reason,
which is not an error to the HTTP client. Send treats it as one: an unsuccessful
response returns an error carrying the reason and status code, and puts both on
the span alongside the APNs message ID. A transport failure — APNs unreachable
rather than unhappy — is reported the same way. Nothing here retries, and there
is no circuit breaker on this path.

# Which failures delete a token

An error wrapping mobile.ErrTokenInvalid tells a registry to drop the token.
Three failures carry it: a token that fails the local format check, and Apple's
Unregistered and ExpiredToken, which mean the app is gone from that device.

BadDeviceToken and DeviceTokenNotForTopic do not. They are what Apple answers for
every token when Environment or BundleID is wrong, so pruning on them would empty
the registry over a setting. They are returned as ordinary errors and counted on
ios_notif_sender_token_mismatches, labeled with the reason. A spike there means
the configuration needs checking.
*/
package apns
