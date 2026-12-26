package http

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/clientaddr"
)

// ErrNilKeyFunc indicates NewMiddleware was called without a key function.
var ErrNilKeyFunc = platformerrors.New("nil rate limit key function for the HTTP middleware")

// KeyFunc extracts the key a request is counted against — the answer to "N per
// second per what". It is pluggable because the platform has no notion of a
// caller to read one from: a service's principal lives wherever its own
// authentication middleware put it.
//
// Returning an empty key with a nil error exempts the request. That is the
// intended way to say "this one is limited somewhere else": an authenticated
// request whose principal-keyed limiter runs on an inner route, say, rather
// than being counted twice.
//
// An error is treated as a failure of the guard, not a verdict from it, and
// resolves the same way an unreachable limiter does — see WithFailClosed.
type KeyFunc func(req *http.Request) (string, error)

// Key prefixes. Every extractor here namespaces what it returns, so that
// composing two of them with FirstNonEmpty cannot have an IP-derived key
// collide with a header-derived one and pool two callers into one bucket.
const (
	ipKeyPrefix     = "ip:"
	headerKeyPrefix = "hdr:"
)

// DefaultIPv6PrefixLength is how much of an IPv6 address the address-based key
// functions keep.
const DefaultIPv6PrefixLength = clientaddr.DefaultIPv6PrefixLength

// AddressOption configures KeyByRemoteAddr and KeyByForwardedFor.
type AddressOption func(*addressConfig)

type addressConfig struct {
	ipv6PrefixLength int
}

func newAddressConfig(opts []AddressOption) addressConfig {
	cfg := addressConfig{ipv6PrefixLength: DefaultIPv6PrefixLength}

	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	return cfg
}

// WithIPv6PrefixLength sets how many leading bits of an IPv6 address identify a
// client, in place of DefaultIPv6PrefixLength. All addresses that share those
// bits share a bucket.
//
// Use a smaller length, such as 56 or 48, where clients are routed more than a
// /64 and rotate through it. 128 gives every address its own bucket, which any
// client with a /64 can use to avoid the limit. IPv4 addresses are not affected.
//
// A length outside 1 to 128 means DefaultIPv6PrefixLength.
func WithIPv6PrefixLength(bits int) AddressOption {
	return func(c *addressConfig) { c.ipv6PrefixLength = bits }
}

// KeyByRemoteAddr keys on the request's RemoteAddr and reads no header itself.
//
// Under net/http, and under this module's routing backends by default, that is
// the address the connection actually came from. A backend configured with
// trusted proxy hops has already replaced it with the client address those
// proxies recorded, so this is the right extractor there too.
//
// This is the safe default, and the only one that is safe with nothing in front
// of the server: X-Forwarded-For is written by the client on a direct
// connection, so a limiter keyed on it can be defeated by sending a different
// value each request — which is precisely the traffic a limiter exists to
// catch. Use KeyByForwardedFor only behind a proxy you control, when the router
// has not been told about it.
//
// An IPv6 address is reduced to its /64, because a client is usually routed at
// least that much and can send each request from a different address in it. See
// WithIPv6PrefixLength.
func KeyByRemoteAddr(opts ...AddressOption) KeyFunc {
	cfg := newAddressConfig(opts)

	return func(req *http.Request) (string, error) {
		return ipKeyPrefix + clientaddr.MaskIPv6(clientaddr.Host(req.RemoteAddr), cfg.ipv6PrefixLength), nil
	}
}

// KeyByForwardedFor keys on the client address recorded in X-Forwarded-For,
// for a server behind trustedProxies proxies that each append to it.
//
// trustedProxies is a count, not a list, and getting it right is the whole
// security of this extractor. Each proxy in the chain appends the address it
// received the request from, so the rightmost trustedProxies entries were
// written by infrastructure you control and the leftmost of those is the client.
// A client that sends its own X-Forwarded-For only pushes its forged entries
// further left, where this never looks.
//
// Count every hop that appends: a CDN in front of a load balancer is two, not
// one. Counting too high reads an entry the client wrote and hands it the
// ability to mint a fresh bucket per request; counting too low pools everyone
// behind one proxy into a single bucket. A header with fewer entries than
// expected, or an entry that is not an IP address, falls back to RemoteAddr
// rather than guessing.
//
// trustedProxies below 1 is a misconfiguration — there is no proxy to trust —
// and is treated as 1.
//
// IPv6 addresses are reduced to their /64, as in KeyByRemoteAddr.
func KeyByForwardedFor(trustedProxies int, opts ...AddressOption) KeyFunc {
	cfg := newAddressConfig(opts)
	hops := max(trustedProxies, 1)

	return func(req *http.Request) (string, error) {
		if addr, ok := clientaddr.FromForwardedFor(req, hops); ok {
			return ipKeyPrefix + clientaddr.MaskIPv6(addr, cfg.ipv6PrefixLength), nil
		}

		return ipKeyPrefix + clientaddr.MaskIPv6(clientaddr.Host(req.RemoteAddr), cfg.ipv6PrefixLength), nil
	}
}

// KeyByHeader keys on a request header — an API key, a tenant ID, whatever the
// service issues to identify a caller.
//
// The value is hashed, not used verbatim. A limiter key travels: it becomes a
// Redis key, and it reaches spans and logs on the way. An API key is a
// credential, and a credential that ends up in a keyspace someone else can list
// has been disclosed. The hash keys just as well, since a limiter only needs
// two requests from the same caller to land on the same string.
//
// A request without the header is exempted rather than pooled under one empty
// key, which would count every anonymous caller against a single bucket.
// Compose with FirstNonEmpty to fall through to an address instead.
//
// Install the middleware after whatever authenticates the header, and have that
// reject a value it does not recognize. Before then the value is only what the
// client chose to send, and a different one on each request is a fresh bucket on
// each request.
func KeyByHeader(name string) KeyFunc {
	return func(req *http.Request) (string, error) {
		value := strings.TrimSpace(req.Header.Get(name))
		if value == "" {
			return "", nil
		}

		sum := sha256.Sum256([]byte(value))

		return headerKeyPrefix + hex.EncodeToString(sum[:]), nil
	}
}

// FirstNonEmpty tries each KeyFunc in order and returns the first non-empty key.
//
// It is how a service expresses a fallback ladder — count an authenticated
// caller by principal, an API client by its key, and everyone else by address:
//
//	FirstNonEmpty(keyByPrincipal, KeyByHeader("X-API-Key"), KeyByRemoteAddr())
//
// That ladder is only safe after the API key has been authenticated. See
// KeyByHeader.
//
// An error from any extractor stops the ladder and is returned. An extractor
// that fails has not established that the caller is unidentified, so falling
// through to a broader key would quietly downgrade the limit for exactly the
// requests something already went wrong on.
func FirstNonEmpty(fns ...KeyFunc) KeyFunc {
	return func(req *http.Request) (string, error) {
		for _, fn := range fns {
			if fn == nil {
				continue
			}

			key, err := fn(req)
			if err != nil {
				return "", err
			}

			if key != "" {
				return key, nil
			}
		}

		return "", nil
	}
}
