/*
Package pubsub is a messagequeue publisher and consumer over Google Cloud
Pub/Sub.

Each provider builds its own Pub/Sub client from the project ID in Config, with
the client library's OpenTelemetry tracing on. Authentication is Application
Default Credentials, and PUBSUB_EMULATOR_HOST points the client at an emulator,
both as the client library resolves them. The client is the Google SDK's type
and never leaves this package, so a move to the SDK's next major is not a major
here.

# Delivery

At-least-once. A handler that succeeds acks; one that returns an error nacks,
and what happens next belongs to the subscription rather than to this code —
its retry policy, its backoff, its dead-letter topic. Handlers must be
idempotent; see the idempotency package. Pub/Sub supplies a delivery attempt
count only for a subscription with a dead-letter policy, and Message.Attempt is
zero otherwise.

One handler runs at a time unless messagequeue.WithConcurrency says otherwise. It
sets the client's MaxOutstandingMessages, which left alone is 1000.

Publish is synchronous despite the client batching underneath: it blocks until
the server has assigned a message ID, and returns a failure to the caller
rather than deferring it to a background flush. It also returns when the caller's
context ends, rather than after the 60 seconds the client allows itself, and the
message may then still be sent. Nothing here retries beyond what
the client does internally.

# Ordering

messagequeue.WithOrderingKey becomes the message's OrderingKey, and every
publisher this package builds is created with the client's EnableMessageOrdering
set — without it the client rejects a keyed message locally, before it reaches
the wire. Turning it on costs unkeyed publishes nothing: those bundle under the
empty key, which the client schedules exactly as it does with ordering off.

The publishing half is all this package can set. Ordered *delivery* also
requires the subscription to have been created with message ordering enabled,
which belongs to whatever provisions the subscription — the same place the
subscription itself comes from. A key published to a subscription without it is
carried and stored, and delivered in whatever order the subscription likes.

A publish that fails on an ordering key pauses that key in the client: every
later message for it is refused until ResumePublish. This package resumes the
key itself on a failed publish. That guard exists for the client's asynchronous
API, where messages are already queued behind the failing one; here Publish
blocks and hands the error back, so nothing is queued and the caller is the one
deciding what happens next — and leaving the key paused would turn one transient
failure into a key that rejects everything with no explanation.

messagequeue.WithDeduplicationKey is accepted and ignored. Pub/Sub does not
deduplicate on a caller-supplied key.

# Names, and what must already exist

A short topic name is qualified to projects/{project}/topics/{name}; a name that
already starts with "projects/" is used as given. The publisher reaches the
topic directly and never calls GetTopic, which keeps the required IAM down to
pubsub.topics.publish — a service that only publishes does not need
pubsub.topics.get.

The consumer derives its subscription from the topic by substitution:
projects/{project}/subscriptions/{name}. The subscription must already exist and
must be named after its topic. Nothing here creates one, and a mismatch is what
Consume returns, rather than an error at construction. The subscription is used
without being looked up first, so roles/pubsub.subscriber is all a consumer needs;
pubsub.subscriptions.get is not in it. Topic and subscription are provisioned by whatever manages the
project's infrastructure.

# Lifecycle

Ping is a no-op — Pub/Sub is a managed service and there is no endpoint worth
probing. Each provider owns the client it built, the one resource it holds, and
Close closes it; every publisher or consumer the provider returned goes with it.

One consumer per topic per provider: a second NewConsumer for the same topic, in
its short or its qualified form, returns
messagequeue.ErrConsumerAlreadyRegistered until the first is closed. Stopping a
publisher releases its topic likewise.

A consumer told to stop waits for its handlers, and then briefly for the client to
send its last acknowledgements. The client does not give up on an unreachable
backend, so the wait is bounded here, and closing the provider is what ends the
client's own retries.
*/
package pubsub
