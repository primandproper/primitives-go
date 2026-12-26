// Package clientaddr works out which address a request came from.
//
// The routing backends and ratelimiting/http both need the answer, and counting
// proxy hops from the wrong end, or off by one, lets a client choose its own
// address. So the count lives here once.
package clientaddr

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

const forwardedForHeader = "X-Forwarded-For"

// FromForwardedFor returns the hops-th entry from the right of X-Forwarded-For,
// which is the client address when hops trusted proxies each append the address
// they were reached from. Entries further left are whatever the client sent.
//
// It reports false when hops is below 1, when the header has fewer than hops
// entries, or when the selected entry is not an IP address. The caller then uses
// the connection's own address. A port on the entry, which some proxies include,
// is dropped: it differs per connection and would make one client look like many.
func FromForwardedFor(req *http.Request, hops int) (string, bool) {
	if hops < 1 {
		return "", false
	}

	// Several header lines are equivalent to one comma-joined line, and proxies
	// emit both spellings.
	entries := strings.Split(strings.Join(req.Header.Values(forwardedForHeader), ","), ",")
	if len(entries) < hops {
		return "", false
	}

	entry := strings.TrimSpace(entries[len(entries)-hops])

	if addr, err := netip.ParseAddr(entry); err == nil {
		return addr.String(), true
	}

	if addrPort, err := netip.ParseAddrPort(entry); err == nil {
		return addrPort.Addr().String(), true
	}

	return "", false
}

// Host returns the host portion of a RemoteAddr, or the value unchanged when it
// carries no port to split off, as one taken from X-Forwarded-For does not.
func Host(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}

	return host
}

type peerContextKey struct{}

// WithPeer returns a context carrying the connection's peer address.
func WithPeer(ctx context.Context, addr string) context.Context {
	return context.WithValue(ctx, peerContextKey{}, addr)
}

// Peer returns the address WithPeer stored, or "" if there is none.
func Peer(ctx context.Context) string {
	if addr, ok := ctx.Value(peerContextKey{}).(string); ok {
		return addr
	}

	return ""
}
