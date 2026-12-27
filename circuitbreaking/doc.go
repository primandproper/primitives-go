/*
Package circuitbreaking implements the circuit breaker pattern for managing service availability and preventing cascading failures.

The breaker itself lives in circuitbreaking/config, which builds one from a
Config and wires its state changes to the pillars: a trip and a reset are each
logged and counted, while the individual failures behind them are only counted —
a dependency that is down produces one failure per attempt for as long as it
stays down, and the trip is the event those are evidence for.

A caller that is let through owes the breaker exactly one outcome, on every path
out of the call. Report derives it from an error: an answer the caller did not
want, and the caller's own cancellation, are not held against the backend.
A call that is let through and then never reaches the backend, because its
input would not encode, reports a success for the same reason.

# Tripping and recovery

A breaker trips when, over the last ten seconds, it has heard at least
MinimumSampleThreshold outcomes and at least ErrorRate percent of them were
failures. By default that is half of at least twenty. The check runs on every
outcome, so the success that completes the sample can be what trips it.

A tripped breaker refuses every call for a fixed OpenDuration, ten seconds by
default. It is then half-open: it admits one trial call and refuses the rest
until that call reports. A success closes the breaker and a failure opens it for
another OpenDuration. The delay does not grow with repeated failures and is not
jittered. Earlier versions backed off exponentially instead, starting at about
half a second.

CanProceed and CannotProceed are the same gate with opposite answers, and
passing it is what takes the trial call's place. Ask one of them, once per call:
a caller that asks twice is refused by its own first question.

A trial call that never reports does not wedge the breaker. Once a breaker has
been half-open for more than twice OpenDuration, the next caller it refuses opens
it again, which counts as a trip, and a new trial call is admitted after
OpenDuration. If the trial was only slow, and reports a success after all, that
success closes the breaker, unless a failure has been reported since. That is a
backstop. Each call that never reports still costs at least
three times OpenDuration of refusals, so report the outcome.

# Telemetry

Every measurement carries the breaker's name as an attribute rather than in the
instrument name, so one breaker's trips can be read on their own and every
breaker's trips can be read together. Name your breakers: an unnamed one is
given a numbered placeholder, which is enough to keep two of them out of the
same series and no help at all to whoever reads the series later.
*/
package circuitbreaking
