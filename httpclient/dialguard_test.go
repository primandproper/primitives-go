package httpclient

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestIsPublicAddress(T *testing.T) {
	T.Parallel()

	for addr, want := range map[string]bool{
		"1.1.1.1":                 true,
		"100.63.255.255":          true,
		"172.32.0.1":              true,
		"192.0.1.1":               true,
		"2606:4700:4700::1111":    true,
		"::ffff:1.1.1.1":          true,
		"64:ff9b::101:101":        true, // NAT64 for 1.1.1.1
		"0.0.0.0":                 false,
		"0.1.2.3":                 false,
		"10.0.0.1":                false,
		"100.100.100.200":         false,
		"127.0.0.1":               false,
		"127.8.8.8":               false,
		"168.63.129.16":           false,
		"169.254.169.254":         false,
		"172.16.0.1":              false,
		"192.0.0.192":             false,
		"192.0.2.1":               false,
		"192.168.1.1":             false,
		"198.19.0.1":              false,
		"198.51.100.1":            false,
		"203.0.113.1":             false,
		"224.0.0.1":               false,
		"240.0.0.1":               false,
		"255.255.255.255":         false,
		"::":                      false,
		"::1":                     false,
		"::ffff:127.0.0.1":        false,
		"::ffff:169.254.169.254":  false,
		"::127.0.0.1":             false,
		"64:ff9b::a9fe:a9fe":      false, // NAT64 for 169.254.169.254
		"64:ff9b:1::1":            false,
		"2001::1":                 false,
		"2001:db8::1":             false,
		"2002:a9fe:a9fe::1":       false,
		"3fff::1":                 false,
		"fd00:ec2::254":           false,
		"fe80::1":                 false,
		"fe80::1%en0":             false,
		"fec0::1":                 false,
		"ff02::1":                 false,
		"2606:4700:4700::1111%e0": true,
		"2001:db8::1%e0":          false,
	} {
		T.Run(addr, func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, want, isPublicAddress(netip.MustParseAddr(addr)))
		})
	}

	T.Run("the zero address", func(t *testing.T) {
		t.Parallel()

		test.False(t, isPublicAddress(netip.Addr{}))
	})
}

func TestWithPublicAddressesOnly(T *testing.T) {
	T.Parallel()

	for _, host := range []string{
		"127.0.0.1",
		"10.0.0.1",
		"169.254.169.254",
		"[::1]",
		"[::ffff:127.0.0.1]",
		"localhost", // a name, so it is judged after it is resolved
	} {
		T.Run(host, func(t *testing.T) {
			t.Parallel()

			resp, err := get(t.Context(), newClient(t, WithPublicAddressesOnly()), "http://"+host+":1/")
			must.ErrorIs(t, err, ErrAddressRefused)
			must.ErrorIs(t, err, ErrAddressNotPublic)
			must.Nil(t, resp)
		})
	}

	T.Run("a listening server hears nothing", func(t *testing.T) {
		t.Parallel()

		var hits atomic.Int32

		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
		t.Cleanup(server.Close)

		_, err := get(t.Context(), newClient(t, WithPublicAddressesOnly()), server.URL)
		must.ErrorIs(t, err, ErrAddressNotPublic)
		test.EqOp(t, int32(0), hits.Load())
	})

	T.Run("a redirect from a public host to a private one", func(t *testing.T) {
		t.Parallel()

		var hits atomic.Int32

		origin := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			hits.Add(1)
			http.Redirect(res, req, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		}))
		t.Cleanup(origin.Close)

		// No test server has a public address, so the guard is the real one with
		// the origin's address let through in place of one.
		client := newClient(t, WithDialGuard(func(addr netip.Addr) error {
			if addr == netip.MustParseAddr("127.0.0.1") {
				return nil
			}

			return publicAddress(addr)
		}))

		_, err := get(t.Context(), client, origin.URL)
		must.ErrorIs(t, err, ErrAddressNotPublic)
		test.EqOp(t, int32(1), hits.Load())
	})
}

func TestWithDialGuard(T *testing.T) {
	T.Parallel()

	allow := func(netip.Addr) error { return nil }

	T.Run("sees the address connected to and may allow it", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		t.Cleanup(server.Close)

		var seen atomic.Value

		client := newClient(t, WithDialGuard(func(addr netip.Addr) error {
			seen.Store(addr)

			return nil
		}))

		resp, err := get(t.Context(), client, server.URL)
		must.NoError(t, err)
		must.NoError(t, resp.Body.Close())
		test.Eq(t, any(netip.MustParseAddr("127.0.0.1")), seen.Load())
	})

	T.Run("guards accumulate", func(t *testing.T) {
		t.Parallel()

		for _, opts := range [][]Option{
			{WithPublicAddressesOnly(), WithDialGuard(allow)},
			{WithDialGuard(allow), WithPublicAddressesOnly()},
			{WithPublicAddressesOnly(), WithDialGuard(nil)},
		} {
			_, err := get(t.Context(), newClient(t, opts...), "http://127.0.0.1:1/")
			test.ErrorIs(t, err, ErrAddressNotPublic)
		}
	})

	T.Run("an address that cannot be read is refused", func(t *testing.T) {
		t.Parallel()

		control := dialControl([]func(netip.Addr) error{allow})
		test.ErrorIs(t, control("tcp", "not an address", nil), ErrAddressRefused)
	})

	// Through a proxy only the proxy's address is dialed, so the guard would be
	// approving a request without having seen where it goes.
	T.Run("a guarded client does not use a proxy", func(t *testing.T) {
		t.Parallel()

		guarded, ok := newClient(t, WithPublicAddressesOnly()).Transport.(*http.Transport)
		must.True(t, ok)
		test.True(t, guarded.Proxy == nil)

		plain, ok := newClient(t).Transport.(*http.Transport)
		must.True(t, ok)
		test.True(t, plain.Proxy != nil)
	})

	T.Run("refused alongside a caller's transport", func(t *testing.T) {
		t.Parallel()

		client, err := NewHTTPClient(WithTransport(stubRoundTripper{}), WithPublicAddressesOnly())
		must.ErrorIs(t, err, ErrDialGuardWithTransport)
		must.Nil(t, client)
	})

	T.Run("a refusal is not retried", func(t *testing.T) {
		t.Parallel()

		var asked atomic.Int32

		boom := platformerrors.New("not on the list")
		client := newClient(t,
			WithRetryPolicy(&immediatePolicy{attempts: 3}),
			WithDialGuard(func(netip.Addr) error {
				asked.Add(1)

				return boom
			}),
		)

		_, err := get(t.Context(), client, "http://127.0.0.1:1/")
		must.ErrorIs(t, err, boom)
		must.ErrorIs(t, err, ErrAddressRefused)
		test.EqOp(t, int32(1), asked.Load())
	})

	T.Run("a refusal says nothing about the host's health", func(t *testing.T) {
		t.Parallel()

		refused := &url.Error{Op: "Get", Err: platformerrors.Join(ErrAddressRefused, ErrAddressNotPublic)}
		test.EqOp(t, OutcomeIgnored, DefaultOutcome(nil, refused))
	})
}
