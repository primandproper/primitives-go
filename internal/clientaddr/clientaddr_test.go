package clientaddr

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shoenig/test"
)

func TestFromForwardedFor(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		name     string
		expected string
		headers  []string
		hops     int
	}{
		{name: "no trusted hops", headers: []string{"203.0.113.7"}, hops: 0},
		{name: "negative hops", headers: []string{"203.0.113.7"}, hops: -1},
		{name: "no header", hops: 1},
		{name: "empty header", headers: []string{""}, hops: 1},
		{name: "one hop", headers: []string{"6.6.6.6, 198.51.100.7"}, hops: 1, expected: "198.51.100.7"},
		{name: "two hops", headers: []string{"6.6.6.6, 203.0.113.7, 198.51.100.7"}, hops: 2, expected: "203.0.113.7"},
		{name: "exactly as many entries as hops", headers: []string{"203.0.113.7,198.51.100.7"}, hops: 2, expected: "203.0.113.7"},
		{name: "fewer entries than hops", headers: []string{"6.6.6.6"}, hops: 2},
		{name: "repeated header lines", headers: []string{"6.6.6.6, 203.0.113.7", "198.51.100.7"}, hops: 2, expected: "203.0.113.7"},
		{name: "an empty entry still counts as a hop", headers: []string{"6.6.6.6, "}, hops: 1},
		{name: "not an address", headers: []string{"6.6.6.6, unknown"}, hops: 1},
		{name: "IPv4 with a port", headers: []string{"203.0.113.7:4711"}, hops: 1, expected: "203.0.113.7"},
		{name: "IPv6", headers: []string{"2001:DB8::1"}, hops: 1, expected: "2001:db8::1"},
		{name: "IPv6 with a port", headers: []string{"[2001:db8::1]:4711"}, hops: 1, expected: "2001:db8::1"},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			for _, header := range tc.headers {
				req.Header.Add(forwardedForHeader, header)
			}

			actual, ok := FromForwardedFor(req, tc.hops)
			test.EqOp(t, tc.expected, actual)
			test.EqOp(t, tc.expected != "", ok)
		})
	}
}

func TestHost(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		name       string
		remoteAddr string
		expected   string
	}{
		{name: "IPv4 with a port", remoteAddr: "203.0.113.9:4711", expected: "203.0.113.9"},
		{name: "bare IPv4", remoteAddr: "203.0.113.9", expected: "203.0.113.9"},
		{name: "IPv6 with a port", remoteAddr: "[2001:db8::1]:4711", expected: "2001:db8::1"},
		{name: "bare IPv6", remoteAddr: "2001:db8::1", expected: "2001:db8::1"},
		{name: "a unix socket peer", remoteAddr: "@", expected: "@"},
		{name: "empty", remoteAddr: "", expected: ""},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, tc.expected, Host(tc.remoteAddr))
		})
	}
}

func TestPeer(T *testing.T) {
	T.Parallel()

	T.Run("returns what WithPeer stored", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "203.0.113.9:1234", Peer(WithPeer(t.Context(), "203.0.113.9:1234")))
	})

	T.Run("is empty when nothing was stored", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "", Peer(t.Context()))
	})
}
