/*
Package redis implements ratelimiting.RateLimiter as a sliding window kept in a
Redis sorted set.

# What choosing it commits you to

The counter lives outside the process, which is the reason to pick it: every
replica counts against the same window, so a limit means the same thing however
many instances are serving. That is what an in-process limiter cannot do — its
limit multiplies by the replica count.

Each Allow is a round trip running a Lua script, so the limiter is on the request
path and costs one. The script drops entries older than the window, counts
what is left, and admits by adding a member — all atomically, which is what keeps
two concurrent requests from both reading a count below the limit and both being
allowed.

The same round trip returns the whole ratelimiting.Decision, so a refusal costs
no more than an admission.

Every admitted request is stored, not merely counted: a window is a sorted set
holding one member per token spent in it, so memory scales with the rate and not
with the number of keys alone. Keys expire at
twice the window, so an idle key cleans itself up.

# Every limiter needs its own name

Keys are written as "ratelimit:<name>:<key>", where the name is Config.Name and
is required. Each limiter trims a key's sorted set to its own window, so two
limiters with different rates writing to the same key would erase and inflate
each other's counts. Give each limiter on a Redis a different name, including
limiters that belong to different services. Replicas of one limiter share its
name, which is what makes them share its count.

# The clock is Redis's

The script reads the time with TIME, so replicas whose clocks disagree still
enforce one limit. A script that reads the time and then writes needs Redis 5 or
later.

# Failure is reported, not decided

A Redis that cannot be reached makes Allow return an error. It does not fall back
to allowing, and it does not fall back to refusing — whether an outage in the
limiter should open the gate or close it is a policy decision belonging to
whatever is being protected, and this package will not make it silently.

# The window is derived, not configured

The limiter is configured as a rate and a burst, and turns that pair into a
window: up to burst requests per window, where the window is how long a full
burst takes to accrue at the steady rate.

On a refusal, RetryAfter is when enough of the oldest entries in the window fall
out of it to make room for the request. ResetAt is when the newest does, and the
window is empty. Nothing reserves the room RetryAfter describes, so a client that
waits exactly that long may still find it taken: the answer is a floor, not a
promise.

# TLS and clusters

The connection is plaintext by default. Set cfg.TLS.Enabled to encrypt it, with
cfg.TLS.CAFile when the server's certificate is not from a public CA; see
config.ClientTLS. cfg.DB selects a database other than 0, which only a server that
is not a cluster has.

A cluster is inferred from more than one address. One reached through a single
address has to be declared with cfg.Cluster, or Allow fails with MOVED for every
key another node holds.
*/
package redis
