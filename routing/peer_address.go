package routing

import (
	"context"

	"github.com/primandproper/primitives-go/v3/internal/clientaddr"
)

// PeerAddress returns the address of the connection a request arrived on, as
// net/http reported it ("host:port"), or "" outside a request served by one of
// this module's backends.
//
// It differs from the request's RemoteAddr only behind trusted proxies, where
// RemoteAddr is the client and this is the nearest proxy. An audit log can
// record both.
func PeerAddress(ctx context.Context) string {
	return clientaddr.Peer(ctx)
}
