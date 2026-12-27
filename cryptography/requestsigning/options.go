package requestsigning

import (
	"slices"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
)

// Option configures signing and verification. One type serves Sign's
// counterpart Verify, NewSigner, and NewVerifier, because the three share a
// notion of what time it is; each option's doc says which of them read it.
type Option func(*config)

// config is what the options set. The clock/pin/tolerance triple is Freshness,
// embedded rather than restated, so this package and every scheme that borrows
// it resolve "now" the same way.
type config struct {
	Freshness
	// schemes are the schemes to mint or accept, as WithScheme gave them.
	schemes []string

	// publicHosts is nil when WithPublicHosts was not given, and only then.
	publicHosts []string
}

func newConfig(opts []Option) *config {
	cfg := &config{Tolerance: DefaultTolerance, schemes: []string{SchemeV2}}

	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	return cfg
}

// WithScheme selects the scheme a Signer mints and the schemes a Verifier
// accepts, in place of SchemeV2. Read by NewSigner and NewVerifier; Verify is
// always v1.
//
// Name SchemeV1 for a webhook, in either direction: v1 signs bytes for a single
// known endpoint.
//
// A Verifier may name several, which is how a fleet moves from one to another.
// Have the verifiers accept both, switch the signers, then drop SchemeV1:
//
//	requestsigning.NewVerifier(keys,
//		requestsigning.WithScheme(requestsigning.SchemeV2, requestsigning.SchemeV1))
//
// Drop it promptly. While a verifier accepts v1, a captured v1 signature works
// for any method, path and query on it.
//
// A Signer mints one scheme, so NewSigner returns ErrInvalidScheme for more than
// one. Both constructors return it for none, or for one this package does not
// have. A later WithScheme replaces an earlier one.
func WithScheme(schemes ...string) Option {
	return func(cfg *config) {
		cfg.schemes = slices.Clone(schemes)
	}
}

// WithPublicHosts states the host or hosts a Verifier is reached at, and makes
// it refuse a request for any other, whichever scheme signed it. Read by
// NewVerifier.
//
// Give it on every verifier that shares a key with another service. The Host
// header is whatever the caller sent, so without this, a request captured on its
// way to one service verifies at another if it is replayed with its Host header
// unchanged.
//
// A verifier behind a proxy needs it for a second reason. The names are the ones
// clients put in their URLs, and the proxy has to pass the Host header through:
// X-Forwarded-Host is not read. A request that arrives with the proxy's upstream
// name in Host is refused.
//
// Each is a bare host, with a port if clients connect to one that is not their
// scheme's default: "api.example.com", "api.example.com:8443". Ports 80 and 443
// both count as no port, because a verifier behind a proxy that terminates TLS
// cannot tell which scheme the client used. A service that speaks plain HTTP on
// 443, or TLS on 80, and is addressed with that port, therefore cannot use this.
//
// NewVerifier returns ErrInvalidPublicHost for an empty list, so an unset
// setting does not quietly become "any host". A later WithPublicHosts replaces
// an earlier one.
func WithPublicHosts(hosts ...string) Option {
	return func(cfg *config) {
		cfg.publicHosts = append([]string{}, hosts...)
	}
}

// WithClock swaps the source of time a Signer stamps with and a Verifier
// compares against. Read by Verify, NewSigner, and NewVerifier.
//
// Inside a testing/synctest bubble clock.NewClock already reads the bubble's
// fake time, so this is for the cases a bubble cannot express — a deliberately
// skewed peer, a clock driven by a test harness. A nil clock is ignored.
func WithClock(c clock.Clock) Option {
	return func(cfg *config) {
		if c != nil {
			cfg.Clock = c
		}
	}
}

// WithTolerance overrides DefaultTolerance — how far the signature's timestamp
// may sit from the verifier's clock. A non-positive duration leaves the default
// in place. Read by Verify and NewVerifier; a Signer has no use for it.
//
// There is deliberately no way to disable the check. A signature with no
// freshness bound is replayable forever, which is the property this scheme
// exists to remove.
func WithTolerance(d time.Duration) Option {
	return func(cfg *config) {
		if d > 0 {
			cfg.Tolerance = d
		}
	}
}

// WithVerificationTime pins the instant a verification compares the signature's
// timestamp against, instead of reading a clock. It exists for tests and for
// replaying a captured request against a known instant, and it wins over
// WithClock. Read by Verify and NewVerifier.
//
// A zero time is ignored, so this cannot accidentally pin verification to the
// Unix epoch and reject everything.
func WithVerificationTime(t time.Time) Option {
	return func(cfg *config) {
		if !t.IsZero() {
			cfg.At = t
		}
	}
}
