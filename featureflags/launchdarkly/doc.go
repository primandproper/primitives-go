/*
Package launchdarkly evaluates feature flags against LaunchDarkly, by way of
OpenFeature.

Choosing it commits a deployment to a LaunchDarkly SDK key and to an
*http.Client, which is required rather than optional: the SDK is configured with
it, so a nil one is a construction error rather than a default transport.

# Construction is a network call

MakeCustomClient blocks until LaunchDarkly has delivered the initial flag
payload or InitTimeout — five seconds when unset — elapses. A service that
cannot reach LaunchDarkly at startup therefore fails to build its flag manager
rather than coming up and answering every flag with its default, which is
indistinguishable from the flags being off. The corollary is that this
constructor is one of the few in the module that can be slow, and the timeout is
the knob for how slow.

# Without LaunchDarkly

Two options replace the connection to LaunchDarkly, for a test or an air-gapped
environment, and either makes construction a local operation:

  - WithOffline is LaunchDarkly with no flags. The client fetches nothing and
    sends nothing, and every evaluation answers as it would for a flag nobody
    has created: the caller's default with featureflags.ErrFlagNotFound, a
    success on the circuit breaker. That is indistinguishable from flags that
    are all off, so an offline manager announces itself: construction logs a
    Warn line saying it is offline and makes no network calls, and its logger
    and every evaluation's span and log context carry offline=true.
  - WithFlagFiles reads flag data from local JSON or YAML files in the SDK's
    file data source format, once, at construction. A missing or malformed
    file is a construction error, a flag the files do not define is
    featureflags.ErrFlagNotFound as it would be against LaunchDarkly, and no
    analytics events are sent.

They are mutually exclusive. Both still take an SDK key and an *http.Client,
because Config and the constructor require them; neither is used to reach
LaunchDarkly.

No option takes the SDK's own configuration type. A caller who needs another
part of it gets a named option here, so that a new major version of
LaunchDarkly's SDK is an internal change to this package rather than a breaking
one to its callers.

# Evaluation

The five evaluation methods and their circuit-breaker protocol come from
featureflags/internal/openfeatureflags, embedded, and are the same code the
posthog sibling runs. LaunchDarkly does distinguish a flag it has never heard of
from one that is off, so the four typed getters report featureflags.ErrFlagNotFound
for a missing key and that outcome scores the breaker a success rather than a
failure. Here that includes CanUseFeature: the caveat in its documentation, that
a provider answers false for a boolean flag it does not know, is true of PostHog
and not of LaunchDarkly, which reports the missing flag as missing.

# Shutdown is mandatory

Each construction registers a uniquely-named provider in OpenFeature's
process-global registry, and that registry has no removal API. Shutdown detaches
the registration by replacing it with the no-op provider and then closes the
LaunchDarkly client. Skipping it leaks the client — and a service that rebuilds
its flag manager on config reload leaks one per cycle, each still holding a
LaunchDarkly connection, until the process exits.

A do container calls Shutdown itself. Close is the same call without a context to
bound it.
*/
package launchdarkly
