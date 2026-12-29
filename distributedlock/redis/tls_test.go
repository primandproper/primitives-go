package redis

import (
	"testing"
	"time"

	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/internal/testcerts"
	"github.com/primandproper/primitives-go/v3/testutils/containers"
	"github.com/primandproper/primitives-go/v3/testutils/containers/redistest"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRedisLocker_Container_TLS(T *testing.T) {
	T.Parallel()
	containers.SkipIfNotRunning(T)

	certs := testcerts.New(T)
	address := redistest.Address(T, redistest.Start(T, redistest.WithTLS(certs.Certificate, certs.Key)))
	trusted := config.ClientTLS{Enabled: true, CAFile: certs.CAFile}

	build := func(t *testing.T, settings config.ClientTLS) *Locker {
		t.Helper()

		l, err := NewRedisLocker(&Config{Addresses: []string{address}, TLS: settings, DB: 1}, cbnoop.NewCircuitBreaker())
		must.NoError(t, err)
		t.Cleanup(func() { _ = l.Close() })

		return l
	}

	T.Run("acquires with TLS", func(t *testing.T) {
		t.Parallel()

		held, err := build(t, trusted).Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)
		test.NoError(t, held.Release(t.Context()))
	})

	for name, settings := range map[string]config.ClientTLS{
		"without TLS":                      {},
		"without trusting the server's CA": {Enabled: true},
	} {
		T.Run("fails "+name, func(t *testing.T) {
			t.Parallel()

			test.Error(t, build(t, settings).Ping(t.Context()))
		})
	}
}
