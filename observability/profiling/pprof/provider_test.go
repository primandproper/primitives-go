package pprof

import (
	"net"
	"net/http"
	"strconv"
	"testing"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// freePort returns a port nothing was listening on a moment ago. Config has no
// way to ask for an ephemeral one, zero being the default port.
func freePort(t *testing.T) uint16 {
	t.Helper()

	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", ":0")
	must.NoError(t, err)
	must.NoError(t, listener.Close())

	return uint16(listener.Addr().(*net.TCPAddr).Port)
}

// getIndex requests the pprof index at host:port.
func getIndex(t *testing.T, host string, port uint16) (int, error) {
	t.Helper()

	url := "http://" + net.JoinHostPort(host, strconv.Itoa(int(port))) + "/debug/pprof/"

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	must.NoError(t, err)

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}

	return res.StatusCode, res.Body.Close()
}

// externalIPv4 returns an IPv4 address of this host that is not loopback.
func externalIPv4(t *testing.T) string {
	t.Helper()

	addrs, err := net.InterfaceAddrs()
	must.NoError(t, err)

	for _, addr := range addrs {
		if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.To4() != nil && ipNet.IP.IsGlobalUnicast() {
			return ipNet.IP.String()
		}
	}

	t.Skip("this host has no address but loopback")

	return ""
}

func TestNewProfilingProvider(T *testing.T) {
	T.Parallel()

	T.Run("nil config is an error, not a noop", func(t *testing.T) {
		t.Parallel()
		p, err := NewProfilingProvider(t.Context(), nil)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
		test.Nil(t, p)
	})

	T.Run("serves from construction until shutdown", func(t *testing.T) {
		t.Parallel()

		port := freePort(t)
		p, err := NewProfilingProvider(t.Context(), &Config{Port: port}, WithLogger(loggingnoop.NewLogger()))
		must.NoError(t, err)

		status, err := getIndex(t, "127.0.0.1", port)
		test.NoError(t, err)
		test.EqOp(t, http.StatusOK, status)

		must.NoError(t, p.Shutdown(t.Context()))

		_, err = getIndex(t, "127.0.0.1", port)
		test.Error(t, err)
	})

	T.Run("listens on loopback only by default", func(t *testing.T) {
		t.Parallel()

		host := externalIPv4(t)
		port := freePort(t)

		p, err := NewProfilingProvider(t.Context(), &Config{Port: port})
		must.NoError(t, err)

		_, err = getIndex(t, host, port)
		test.Error(t, err)

		must.NoError(t, p.Shutdown(t.Context()))
	})

	T.Run("listens on all interfaces when told to", func(t *testing.T) {
		t.Parallel()

		host := externalIPv4(t)
		port := freePort(t)

		p, err := NewProfilingProvider(t.Context(), &Config{Address: "0.0.0.0", Port: port})
		must.NoError(t, err)

		for _, h := range []string{"127.0.0.1", host} {
			status, getErr := getIndex(t, h, port)
			test.NoError(t, getErr)
			test.EqOp(t, http.StatusOK, status)
		}

		must.NoError(t, p.Shutdown(t.Context()))
	})

	T.Run("a port in use is an error", func(t *testing.T) {
		t.Parallel()

		listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
		must.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })

		p, err := NewProfilingProvider(t.Context(), &Config{Port: uint16(listener.Addr().(*net.TCPAddr).Port)})
		test.Error(t, err)
		test.Nil(t, p)
	})

	T.Run("with mutex and block profiling", func(t *testing.T) {
		t.Parallel()

		p, err := NewProfilingProvider(t.Context(), &Config{
			Port:               freePort(t),
			EnableMutexProfile: true,
			EnableBlockProfile: true,
		})
		must.NoError(t, err)
		must.NoError(t, p.Shutdown(t.Context()))
	})
}
