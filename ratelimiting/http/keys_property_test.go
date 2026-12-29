package http

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/internal/clientaddr"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

const forwardedFor = "X-Forwarded-For"

// propertyIPv4Gen draws an IPv4 address, sometimes in its IPv4-mapped IPv6 form,
// which is documented to be the same client.
func propertyIPv4Gen() *rapid.Generator[netip.Addr] {
	return rapid.Custom(func(t *rapid.T) netip.Addr {
		addr := netip.AddrFrom4([4]byte(rapid.SliceOfN(rapid.Byte(), 4, 4).Draw(t, "ipv4")))
		if rapid.Bool().Draw(t, "mapped") {
			return netip.AddrFrom16(addr.As16())
		}

		return addr
	})
}

// propertyIPv6Gen draws an IPv6 address, sometimes with a zone, which is not part
// of the prefix. It leaves out IPv4-mapped addresses: those are IPv4 clients.
func propertyIPv6Gen() *rapid.Generator[netip.Addr] {
	return rapid.Custom(func(t *rapid.T) netip.Addr {
		addr := netip.AddrFrom16([16]byte(rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(t, "ipv6")))

		return addr.WithZone(rapid.SampledFrom([]string{"", "", "eth0"}).Draw(t, "zone"))
	}).Filter(func(addr netip.Addr) bool { return !addr.Is4In6() })
}

// flipBit returns addr with one bit changed, counting from the most significant.
func flipBit(addr netip.Addr, bit int) netip.Addr {
	b := addr.AsSlice()
	b[bit/8] ^= 0x80 >> (bit % 8)

	flipped, _ := netip.AddrFromSlice(b)

	return flipped.WithZone(addr.Zone())
}

// spell writes addr one of the ways it can be spelled.
func spell(t *rapid.T, addr netip.Addr) string {
	return rapid.SampledFrom([]string{
		addr.String(),
		addr.StringExpanded(),
		strings.ToUpper(addr.String()),
	}).Draw(t, "spelling")
}

// addressKeys is addr's key from each extractor, given the address the way that
// extractor receives it.
func addressKeys(t *rapid.T, addr string, opts ...AddressOption) map[string]string {
	port := rapid.SampledFrom([]string{"1", "443", "65535"}).Draw(t, "port")

	keys := map[string]string{}
	for name, tc := range map[string]struct {
		fn  KeyFunc
		req *http.Request
	}{
		"KeyByRemoteAddr": {
			fn:  KeyByRemoteAddr(opts...),
			req: &http.Request{RemoteAddr: net.JoinHostPort(addr, port)},
		},
		"KeyByForwardedFor": {
			fn:  KeyByForwardedFor(1, opts...),
			req: &http.Request{RemoteAddr: "10.0.0.1:443", Header: http.Header{forwardedFor: {addr}}},
		},
		"KeyByForwardedFor falling back": {
			fn:  KeyByForwardedFor(1, opts...),
			req: &http.Request{RemoteAddr: net.JoinHostPort(addr, port)},
		},
	} {
		key, err := tc.fn(tc.req)
		must.NoError(t, err)

		keys[name] = key
	}

	return keys
}

// TestProperty_AddressKeys_GroupIPv6ByPrefix often draws the second address one
// bit away from the first, so that pairs differing on either side of the prefix's
// end are common.
func TestProperty_AddressKeys_GroupIPv6ByPrefix(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		length := rapid.IntRange(-1, 130).Draw(t, "prefixLength")

		// A length outside 1 to 128 means the default.
		effective := length
		if length < 1 || length > 128 {
			effective = DefaultIPv6PrefixLength
		}

		first := propertyIPv6Gen().Draw(t, "first")
		second := rapid.OneOf(
			propertyIPv6Gen(),
			rapid.Map(rapid.IntRange(0, 127), func(bit int) netip.Addr { return flipBit(first, bit) }),
			rapid.Just(flipBit(first, effective-1)),
			rapid.Just(flipBit(first, min(effective, 127))),
		).Filter(func(addr netip.Addr) bool { return !addr.Is4In6() }).Draw(t, "second")

		shared := netip.PrefixFrom(first.WithZone(""), effective).Contains(second.WithZone(""))

		firstKeys := addressKeys(t, spell(t, first), WithIPv6PrefixLength(length))
		secondKeys := addressKeys(t, spell(t, second), WithIPv6PrefixLength(length))

		for name, key := range firstKeys {
			test.EqOp(t, shared, key == secondKeys[name], test.Sprintf("%s: %s and %s", name, first, second))
		}
	})
}

// TestProperty_AddressKeys_SeparateIPv4 holds under every prefix length, since
// that applies to IPv6 alone.
func TestProperty_AddressKeys_SeparateIPv4(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		length := WithIPv6PrefixLength(rapid.IntRange(-1, 130).Draw(t, "prefixLength"))

		first := propertyIPv4Gen().Draw(t, "first")
		second := rapid.OneOf(
			propertyIPv4Gen(),
			rapid.Just(first.Unmap()),
			rapid.Map(rapid.IntRange(0, 31), func(bit int) netip.Addr { return flipBit(first.Unmap(), bit) }),
		).Draw(t, "second")

		firstKeys := addressKeys(t, first.String(), length)
		secondKeys := addressKeys(t, second.String(), length)

		for name, key := range firstKeys {
			test.EqOp(t, first.Unmap() == second.Unmap(), key == secondKeys[name], test.Sprintf("%s: %s and %s", name, first, second))
		}
	})
}

// TestProperty_KeyByForwardedFor_IgnoresWhatTheClientPrepends sends one request
// with the entries the trusted proxies wrote, and again with whatever a client
// put in front of them. Each proxy may append to the last header line or add a
// line of its own.
func TestProperty_KeyByForwardedFor_IgnoresWhatTheClientPrepends(T *testing.T) {
	T.Parallel()

	addresses := rapid.Map(rapid.OneOf(propertyIPv4Gen(), propertyIPv6Gen()), netip.Addr.String)

	rapid.Check(T, func(t *rapid.T) {
		// What a proxy writes is usually an address, but some write "unknown",
		// which falls back to RemoteAddr.
		trusted := rapid.SliceOfN(rapid.OneOf(addresses, addresses, rapid.Just("unknown")), 1, 4).Draw(t, "trusted")
		forged := rapid.SliceOfN(rapid.OneOf(
			addresses,
			rapid.SampledFrom([]string{"", ",", ", ", "unknown"}),
			rapid.String(),
		), 1, 5).Draw(t, "forged")

		keyFor := func(lines []string) string {
			for _, entry := range trusted {
				if len(lines) == 0 || rapid.Bool().Draw(t, "own line") {
					lines = append(lines, entry)
				} else {
					lines[len(lines)-1] += ", " + entry
				}
			}

			key, err := KeyByForwardedFor(len(trusted))(&http.Request{
				RemoteAddr: "10.0.0.1:443",
				Header:     http.Header{forwardedFor: lines},
			})
			must.NoError(t, err)

			return key
		}

		expected := ipKeyPrefix + "10.0.0.1"
		if trusted[0] != "unknown" {
			expected = ipKeyPrefix + clientaddr.MaskIPv6(trusted[0], DefaultIPv6PrefixLength)
		}

		test.EqOp(t, expected, keyFor(nil))
		test.EqOp(t, expected, keyFor(forged))
	})
}
