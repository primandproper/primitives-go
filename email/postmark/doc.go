/*
Package postmark sends email through Postmark.

Choosing it commits a deployment to a Postmark server token, which is
per-server rather than per-account and therefore selects which stream the mail
is billed and reported against. Config.BaseURL overrides the API host, which is
what points the package at an httptest server.

# What one send is

SendEmail delivers one message, HTML with an optional plain-text alternative, to
one recipient and returns when Postmark has answered, returning its message ID
in the Receipt and recording it on the span. Postmark's webhooks report the same
ID as MessageID. It is synchronous and does not retry; a failed send scores the
circuit breaker, and while that breaker is open every call returns
circuitbreaking.ErrCircuitBroken. Addresses are rendered through
email.FormatAddress, which quotes the display name so a comma in it cannot
inject recipients.

The context bounds the request: cancelling it, or letting its deadline lapse,
aborts a send in flight. An aborted send may still have been accepted by
Postmark. A cancellation does not count against the circuit breaker, and a
lapsed deadline does; see circuitbreaking.Report.
*/
package postmark
