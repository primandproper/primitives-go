/*
Package http adapts ratelimiting to inbound HTTP.

It is a routing.Middleware that spends a token per request and answers 429 when
there is none — the inbound counterpart to httpclient.WithRateLimit, over the
same ratelimiting.RateLimiter, so one configured limiter governs both directions.

	limiter, err := ratelimitingcfg.NewRateLimiter(ctx, cfg.RateLimiting)
	if err != nil {
		return err
	}

	mw, err := ratelimitinghttp.NewMiddleware(limiter,
		ratelimitinghttp.FirstNonEmpty(
			keyByPrincipal,                              // yours
			ratelimitinghttp.KeyByHeader("X-API-Key"),
			ratelimitinghttp.KeyByRemoteAddr(),
		),
		ratelimitinghttp.WithMetricsProvider(pillars.Metrics),
	)
	if err != nil {
		return err
	}

	router.Use(authenticate, mw) // after authentication; see below

It never reads the request body, so a global Router.Use costs upload routes
nothing — unlike the idempotency middleware, which is documented as per-route
for exactly that reason. Install it per route with routing.WithMiddleware when
one endpoint is far more expensive than the rest and deserves its own budget.

Each limiter needs its own name, set as Name on ratelimitingcfg.Config. Limiters
on one Redis that share a name share their counts, so a loose limiter on most
routes would erase and inflate the counts of a strict one on the login route:

	RateLimiting:      ratelimitingcfg.Config{Name: "myservice-api", ...},
	LoginRateLimiting: ratelimitingcfg.Config{Name: "myservice-login", ...},

Services that share a Redis need different names too, which is why these include
the service's.

# Keying

The key is what "N per second per what" resolves to, and there is no default
because the wrong answer is worse than no limiter at all. Keying an
authenticated API on addresses pools a whole office behind one bucket; keying a
public one on a client-supplied header hands out a fresh bucket per request.

KeyByRemoteAddr is the only extractor that is safe with nothing in front of the
server. It is also the one to use behind a proxy when the routing backend is
configured with TrustedProxyHops, which makes RemoteAddr the client address.
Behind a proxy the router was not told about, KeyByForwardedFor(n) reads the client address out of
X-Forwarded-For, counting n trusted appending hops from the right — a CDN in
front of a load balancer is two, not one. KeyByHeader hashes what it reads,
because a limiter key becomes a Redis key and an API key that lands in a
keyspace has been disclosed.

A KeyFunc that returns "" exempts the request. That is how a route says it is
counted somewhere else rather than twice.

KeyByRemoteAddr and KeyByForwardedFor count IPv6 clients by /64 rather than by
address, because one client can send from every address in its /64.
WithIPv6PrefixLength changes the length.

# A header key must be authenticated first

Anyone can send any value in a header. If this middleware runs before the header
has been authenticated, a client that sends a random X-API-Key on each request
gets a fresh bucket on each request, and is not limited at all. Each of those
buckets also takes up room in the limiter's store.

So install a middleware that uses KeyByHeader, including inside FirstNonEmpty,
after the one that checks the header and rejects values it does not recognize:

	router.Use(authenticateAPIKey, mw)

To limit requests that have not been authenticated yet, such as the
authentication attempts themselves, install a second middleware in front of it
that keys on the address alone.

# What the client is told

Every response the limiter ruled on carries three headers, from the same decision
that allowed or refused it:

	RateLimit-Limit      the limit the request was counted against
	RateLimit-Remaining  how much of it is left
	RateLimit-Reset      seconds until all of it is available again

Where two of these middlewares run on one request, the headers describe the last
one to rule. A limiter that states no limit, such as the noop, sends none.

A refusal also carries Retry-After. A refusal without a hint relocates load rather
than shedding it: every refused client picks its own interval, and clients that
guess tend to guess alike. The delay is the decision's RetryAfter, which the
in-memory and Redis limiters both compute, and DefaultRetryAfter for a limiter
that has no estimate. WithoutFallbackRetryAfter sends nothing rather than a guess.

# When the limiter cannot answer

Redis unreachable, or a key extractor that failed, is a fault in the guard
rather than a verdict from it. By default those requests are let through and
counted in ratelimiting_http_errors: failing closed would turn one dependency's
bad minute into a total outage of the thing being guarded. WithFailClosed
inverts that for endpoints where admitting everyone is the worse failure.

# The wire shape

Refusals render through routing.DefaultErrorBody: the platform APIError
envelope with code E116, exactly what the Router produces for a handler that
returned ratelimiting.ErrRateLimited. A service that replaced that envelope
passes its own encoder to WithErrorEncoder — the same one it gave the Router —
so a 429 arrives in the shape its clients already parse.
*/
package http

//platform:transport middleware: a token per request, 429 when there is none
