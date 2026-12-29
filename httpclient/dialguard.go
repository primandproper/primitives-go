package httpclient

import (
	"net/netip"
	"slices"
	"syscall"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

var (
	// ErrAddressRefused is what a request fails with when a dial guard refused
	// the address it was about to connect to. The guard's own error is in the
	// chain beside it.
	//
	// It says nothing about the host's health and another attempt would be
	// refused the same way, so DefaultOutcome ignores it and the retry transport
	// does not retry it.
	ErrAddressRefused = platformerrors.New("dial guard refused the address")

	// ErrAddressNotPublic is WithPublicAddressesOnly's reason for refusing an
	// address. It always arrives with ErrAddressRefused.
	ErrAddressNotPublic = platformerrors.New("address is not publicly routable")

	// ErrDialGuardWithTransport is returned by NewHTTPClient when a dial guard
	// and WithTransport are both given. The guard lives in the dialer this
	// package builds, and a caller's transport does its own dialing, so the
	// client would look guarded and not be.
	ErrDialGuardWithTransport = platformerrors.New("a dial guard cannot be enforced on a caller-supplied transport")
)

// nonPublicPrefixes are the ranges publicAddress refuses beyond those netip has
// a method for: the entries of the IANA special-purpose registries that are not
// globally reachable, and the ones that reach something other than what they
// name.
//
// The IPv6 entries are only those inside 2000::/3, since publicAddress refuses
// everything outside it.
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),        // "this network"; Linux connects 0.0.0.0 to itself
	netip.MustParsePrefix("100.64.0.0/10"),    // carrier-grade NAT, and Alibaba Cloud's metadata service
	netip.MustParsePrefix("168.63.129.16/32"), // Azure's host agent, on an otherwise public address
	netip.MustParsePrefix("192.0.0.0/24"),     // IETF protocol assignments, and Oracle Cloud's metadata service
	netip.MustParsePrefix("192.0.2.0/24"),     // documentation
	netip.MustParsePrefix("192.88.99.0/24"),   // 6to4 relay anycast, deprecated
	netip.MustParsePrefix("198.18.0.0/15"),    // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"),  // documentation
	netip.MustParsePrefix("203.0.113.0/24"),   // documentation
	netip.MustParsePrefix("240.0.0.0/4"),      // reserved, and the broadcast address
	netip.MustParsePrefix("2001::/23"),        // IETF protocol assignments, Teredo included
	netip.MustParsePrefix("2001:db8::/32"),    // documentation
	netip.MustParsePrefix("2002::/16"),        // 6to4, which embeds an IPv4 address
	netip.MustParsePrefix("3fff::/20"),        // documentation
}

var (
	// globalUnicastIPv6 is the only IPv6 space IANA has allocated for global
	// unicast.
	globalUnicastIPv6 = netip.MustParsePrefix("2000::/3")

	// nat64Prefix is the well-known NAT64 prefix, whose last four bytes are the
	// IPv4 address the connection really goes to.
	nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")
)

// publicAddress is the guard WithPublicAddressesOnly installs.
func publicAddress(addr netip.Addr) error {
	if !isPublicAddress(addr) {
		return platformerrors.Wrapf(ErrAddressNotPublic, "address %s", addr)
	}

	return nil
}

// isPublicAddress reports whether addr is a globally reachable unicast address.
func isPublicAddress(addr netip.Addr) bool {
	// A Prefix contains no address that has a zone, so one left on would skip
	// every check below that uses a Prefix.
	addr = addr.Unmap().WithZone("")

	if nat64Prefix.Contains(addr) {
		// On an IPv6-only network with DNS64 every IPv4 destination looks like
		// this, so it is judged by where it leads.
		raw := addr.As16()

		return isPublicAddress(netip.AddrFrom4([4]byte(raw[12:])))
	}

	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}

	if addr.Is6() && !globalUnicastIPv6.Contains(addr) {
		return false
	}

	return !slices.ContainsFunc(nonPublicPrefixes, func(prefix netip.Prefix) bool { return prefix.Contains(addr) })
}

// dialControl adapts guards to net.Dialer.Control, which runs once per
// connection attempt, after name resolution and before the connect, with the
// literal address about to be connected to.
func dialControl(guards []func(netip.Addr) error) func(network, address string, conn syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		target, err := netip.ParseAddrPort(address)
		if err != nil {
			// An address the guards cannot be shown is one they cannot allow.
			return platformerrors.Join(ErrAddressRefused, err)
		}

		for _, guard := range guards {
			if err = guard(target.Addr().Unmap()); err != nil {
				return platformerrors.Join(ErrAddressRefused, err)
			}
		}

		return nil
	}
}
