package grpc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/clientaddr"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
)

// ErrNilKeyFunc indicates the interceptor was built without a key function.
var ErrNilKeyFunc = platformerrors.New("nil rate limit key function for the gRPC interceptor")

// KeyFunc extracts the key an RPC is counted against. It is given the server
// info as well as the context, so a service can limit one expensive method
// harder than the rest by folding info.FullMethod into the key.
//
// Returning an empty key with a nil error exempts the RPC. An error is treated
// as a failure of the guard rather than a verdict from it — see WithFailClosed.
type KeyFunc func(ctx context.Context, info *grpc.UnaryServerInfo) (string, error)

// Key prefixes, so that composing extractors cannot collide a peer-derived key
// with a metadata-derived one.
const (
	peerKeyPrefix     = "peer:"
	metadataKeyPrefix = "md:"
)

// DefaultIPv6PrefixLength is how much of an IPv6 address the address-based key
// functions keep.
const DefaultIPv6PrefixLength = clientaddr.DefaultIPv6PrefixLength

// AddressOption configures KeyByPeer.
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

// KeyByPeer keys on the address the RPC's connection came from.
//
// It is the safe default and, with nothing in front of the server, the only
// safe one: metadata is written by the caller. Behind a proxy every RPC
// arrives from the proxy, so this pools all of them into one bucket — key on
// whatever the proxy asserts instead, via KeyByMetadata.
//
// An IPv6 address is reduced to its /64, because a client is usually routed at
// least that much and can open each connection from a different address in it.
// See WithIPv6PrefixLength.
func KeyByPeer(opts ...AddressOption) KeyFunc {
	cfg := newAddressConfig(opts)

	return func(ctx context.Context, _ *grpc.UnaryServerInfo) (string, error) {
		p, ok := peer.FromContext(ctx)
		if !ok || p.Addr == nil {
			return "", nil
		}

		// An address with no port to split off — a unix socket, say — keys on
		// itself. That is a fallback, not a failure: the caller is still
		// identified, and refusing to key it would exempt it from the limit.
		addr := clientaddr.MaskIPv6(clientaddr.Host(p.Addr.String()), cfg.ipv6PrefixLength)

		return peerKeyPrefix + addr, nil
	}
}

// KeyByMetadata keys on an incoming metadata value — an API key, a tenant ID,
// whatever the service issues to identify a caller.
//
// The value is hashed rather than used verbatim, for the reason the HTTP
// package's KeyByHeader gives: a limiter key becomes a Redis key and reaches
// spans on the way, and a credential that lands in a keyspace has been
// disclosed. An RPC without the metadata is exempted rather than pooled under
// one empty key; compose with FirstNonEmpty to fall through to the peer.
//
// Only the first value is read. Metadata is multi-valued, and a caller that
// sends two would otherwise get a different key per ordering.
//
// Install the interceptor after whatever authenticates the metadata, and have
// that reject a value it does not recognize. Before then the value is only what
// the caller chose to send, and a different one on each RPC is a fresh bucket on
// each RPC.
func KeyByMetadata(name string) KeyFunc {
	return func(ctx context.Context, _ *grpc.UnaryServerInfo) (string, error) {
		values := metadata.ValueFromIncomingContext(ctx, name)
		if len(values) == 0 {
			return "", nil
		}

		value := strings.TrimSpace(values[0])
		if value == "" {
			return "", nil
		}

		sum := sha256.Sum256([]byte(value))

		return metadataKeyPrefix + hex.EncodeToString(sum[:]), nil
	}
}

// PerMethod scopes another extractor's key to the method being called, giving
// every method its own bucket per caller rather than one shared between them.
//
// Use it where one method is far more expensive than its neighbors and should
// not be able to spend the budget they need. The method name is bounded — it
// comes from the service definition, not from the caller — so it is safe to
// concatenate into a key.
//
// An exempted key stays exempt: scoping nothing to a method is still nothing.
func PerMethod(fn KeyFunc) KeyFunc {
	return func(ctx context.Context, info *grpc.UnaryServerInfo) (string, error) {
		key, err := fn(ctx, info)
		if err != nil || key == "" {
			return "", err
		}

		return info.FullMethod + "|" + key, nil
	}
}

// FirstNonEmpty tries each KeyFunc in order and returns the first non-empty
// key. An error stops the ladder and is returned rather than falling through:
// an extractor that failed has not established that the caller is
// unidentified, and a broader key would quietly loosen the limit on exactly
// the RPCs something already went wrong on.
func FirstNonEmpty(fns ...KeyFunc) KeyFunc {
	return func(ctx context.Context, info *grpc.UnaryServerInfo) (string, error) {
		for _, fn := range fns {
			if fn == nil {
				continue
			}

			key, err := fn(ctx, info)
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
