/*
Package posthog reports analytics events to PostHog.

Choosing it commits a deployment to a PostHog project API key and, unless
WithEndpoint (or Config.Endpoint, through analytics/config) names EU Cloud or a
self-hosted instance, to PostHog US Cloud.

# A nil error means buffered, not delivered

AddUser, EventOccurred, and EventOccurredAnonymous hand the event to the PostHog
client's in-memory buffer and return. Nothing about the return value describes
what happened on the network, because at that point nothing has: a background
flush delivers later, and the only report of a delivery that failed is the error
counter and the log line this package records from the client's Failure
callback. That line names the event and its UUID and deliberately omits its
properties, which are the caller's data rather than this service's.

Two things follow. Shutdown is the final flush and its error is the last chance
anyone has to learn that buffered events did not arrive, so a process that exits
without calling it drops whatever was still in the buffer, silently. And the
circuit breaker is driven from those delivery callbacks rather than from the
enqueue, so it tracks whether PostHog is accepting events rather than whether
the buffer accepted them.

A do container calls Shutdown itself, and Close is the same call. It waits no
longer than its context allows, and an error matching the context's means events
may still have been in the buffer.

The breaker is a constructor argument rather than an option, and a nil one never
opens. While it is open, every call returns circuitbreaking.ErrCircuitBroken without enqueueing.
Nothing here retries.

# Delivery settings

WithFlushInterval sets how often the buffer is flushed and WithBatchSize how
many events one request carries; a full batch is flushed without waiting for the
interval. Either one left out keeps the PostHog SDK's default. Each must be
positive: the SDK reads zero as "use the default" and refuses a negative value,
so NewEventReporter reports ErrInvalidFlushInterval or ErrInvalidBatchSize
rather than handing on a setting it would misread.

No option takes the SDK's own configuration type, and none reaches its delivery
callback, so the circuit breaker is always driven by delivery outcomes. A caller
who needs another part of the SDK's configuration gets a named option here, so
that a new major version of posthog-go is an internal change to this package
rather than a breaking one to its callers.

# Compared with the segment sibling

The segment implementation has no endpoint setting and no delivery settings.
*/
package posthog
