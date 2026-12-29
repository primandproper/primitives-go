/*
Package fcm sends push notifications to Android devices through Firebase Cloud
Messaging.

An entirely empty Config is a valid one: it asks for Application Default
Credentials, which is how a service running on GCP normally authenticates.
Config.CredentialsPath names a Firebase service account JSON file instead, for
everywhere else. Selecting this provider is what turns Android push on — the
config validates nothing, because there is nothing it could require that would
not break the ADC case.

That is the sharpest contrast with the apns sibling, which has no ambient
credential path at all and requires four values before it will build.

# What a notification can carry

Send carries a mobile.Message's title, body, data, collapse key, TTL and sound.
Priority, channel ID, icon and click action are not exposed, and there is no
topic or condition fan-out: this is one message to one token. From Android 8 on,
the app's notification channel decides the sound and Sound is ignored.

FCM has no badge concept, so Send logs and drops a Badge rather than pretending
it was delivered.
A caller that needs a badge on Android has to carry it in application state.

# Failures

The FCM message ID is recorded on the span for a successful send. A failure
comes back as the SDK's error, wrapped. An unregistered token, or one minted for
another Firebase project, is also joined with mobile.ErrTokenInvalid.

The SDK's error is in the chain, but messaging.IsUnregistered and its siblings
look only at the exact error they are given. A caller that wants one of them has
to unwrap to the SDK's error first; errors.Is with mobile.ErrTokenInvalid needs
no such care.

Nothing here retries, and there is no circuit breaker on this path.
*/
package fcm
