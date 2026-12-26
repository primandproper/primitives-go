package httpclient

import (
	"net"
	"net/http"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const (
	defaultKeepAlive           = 30 * time.Second
	defaultTLSHandshakeTimeout = 10 * time.Second
)

// buildClient constructs an HTTP client from resolved options.
func (c *clientConfig) buildClient() (*http.Client, error) {
	if c.transport != nil && len(c.dialGuards) > 0 {
		return nil, ErrDialGuardWithTransport
	}

	obs, err := newTransportObserver(c.logger, c.tracerProvider, c.metricsProvider)
	if err != nil {
		return nil, platformerrors.Wrap(err, "instrumenting the HTTP client")
	}

	transport := c.transport
	if transport == nil {
		dialer := &net.Dialer{
			Timeout:   c.timeout,
			KeepAlive: defaultKeepAlive,
		}
		proxy := http.ProxyFromEnvironment

		if len(c.dialGuards) > 0 {
			dialer.Control = dialControl(c.dialGuards)

			// Through a proxy the guard would judge the proxy's address and
			// never see the target's.
			proxy = nil
		}

		transport = &http.Transport{
			Proxy:       proxy,
			DialContext: dialer.DialContext,
			// net/http turns automatic HTTP/2 off when DialContext is set.
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          c.maxIdleConns,
			MaxIdleConnsPerHost:   c.maxIdleConnsPerHost,
			TLSHandshakeTimeout:   defaultTLSHandshakeTimeout,
			ExpectContinueTimeout: 2 * c.timeout,
			IdleConnTimeout:       3 * c.timeout,
		}
	}

	if c.tracing {
		// The provider is passed explicitly: otelhttp falls back to the
		// OpenTelemetry global when it is not, which means a service that
		// configured a provider of its own would have its client spans quietly
		// go somewhere else. EnsureTracerProvider makes the absent case a noop
		// provider rather than that global.
		//
		// spanURLTransport goes directly inside it, to take the query back out
		// of the URL otelhttp records on the span.
		transport = otelhttp.NewTransport(
			&spanURLTransport{base: transport},
			otelhttp.WithSpanNameFormatter(tracing.FormatSpan),
			otelhttp.WithTracerProvider(tracing.EnsureTracerProvider(c.tracerProvider)),
		)
	}

	// The middlewares wrap inside-out, so this reads bottom-up: the signer is
	// nearest the wire and the credential is outermost. The nesting is
	// fixed rather than following the order the options were passed, because
	// only one arrangement of them is correct and a caller who got it wrong
	// would have a client that looks protected and is not.
	//
	// Tracing sits below all of them, so each attempt is its own client span
	// rather than one span covering a loop.
	layered := false

	// Signing lowest of all, for two reasons. Below retry, so every attempt is
	// signed afresh — a retry carrying the first attempt's timestamp arrives
	// stale after a long backoff, and is refused. Below the limiter, so a
	// request that never leaves is never signed: a key resolution and an HMAC
	// over the whole body is real work to spend on something being dropped.
	if c.signer != nil {
		c.signer.base = transport
		c.signer.obs = obs
		transport = c.signer
		layered = true
	}

	if c.rateLimiter != nil {
		c.rateLimiter.base = transport
		c.rateLimiter.obs = obs
		transport = c.rateLimiter
		layered = true
	}

	// Retry above the limiter: every attempt it makes spends a token, so a retry
	// storm is charged against the provider's budget instead of slipping past it.
	if c.retry != nil {
		c.retry.base = transport
		c.retry.obs = obs
		transport = c.retry
		layered = true
	}

	// The breaker above the retry loop: an open circuit rejects before the loop
	// is entered, which is the difference between failing fast and failing fast
	// three times with backoff in between.
	if c.breaker != nil {
		c.breaker.base = transport
		c.breaker.obs = obs
		transport = c.breaker
		layered = true
	}

	// The response cache above all three, because a hit is not a request. It
	// reaches no wire, so it must not report an outcome to a circuit or spend a
	// token from a budget that counts requests the origin actually saw — and
	// the only placement that guarantees that is one where the hit returns
	// before either layer is consulted.
	if c.responseCache != nil {
		c.responseCache.base = transport
		c.responseCache.obs = obs
		transport = c.responseCache
		layered = true
	}

	// The credential above the cache, which is the point of it: the cache keys on
	// the Authorization header it sees, and one added below it would leave two
	// tenants' requests looking identical.
	if c.authorization != nil {
		c.authorization.base = transport
		c.authorization.obs = obs
		transport = c.authorization
		layered = true
	}

	// Above even the credential, and only when there is something for it to
	// describe: a client with no middleware has nothing between the caller and
	// the tracing transport, so a second span would only duplicate the one
	// otelhttp already emits.
	if layered {
		transport = &observedTransport{base: transport, obs: obs}
	}

	// Outermost, because a cache hit never reaches the layers below. Installed
	// only when a limit was named, since an exchange has the default already.
	if c.maxResponseBody > 0 {
		transport = &responseLimitTransport{base: transport, limit: c.maxResponseBody}
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   c.timeout,
	}

	// http.Client follows a redirect above the transport, so no layer built
	// here can stop one; each hop is a new request through all of them. Only
	// CheckRedirect sits where the decision is made. A nil one keeps
	// http.Client's own policy.
	if !c.followsRedirects() {
		client.CheckRedirect = refuseRedirect
	}

	return client, nil
}

// refuseRedirect hands the redirect itself back to the caller as the response,
// rather than an error: a 3xx is what the server said, and code reading the
// status should not need a second way to find it.
func refuseRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}
