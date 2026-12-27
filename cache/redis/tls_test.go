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

func TestCache_Container_TLS(T *testing.T) {
	T.Parallel()
	containers.SkipIfNotRunning(T)

	certs := testcerts.New(T)
	address := redistest.Address(T, redistest.Start(T, redistest.WithTLS(certs.Certificate, certs.Key)))
	trusted := config.ClientTLS{Enabled: true, CAFile: certs.CAFile}

	build := func(t *testing.T, settings config.ClientTLS) *Cache[example] {
		t.Helper()

		c, err := NewRedisCache[example](&Config{Addresses: []string{address}, TLS: settings, DB: 1}, time.Minute, cbnoop.NewCircuitBreaker())
		must.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		return c
	}

	T.Run("round trips with TLS", func(t *testing.T) {
		t.Parallel()

		c := build(t, trusted)
		must.NoError(t, c.Set(t.Context(), "k", &example{Name: "x"}))

		got, err := c.Get(t.Context(), "k")
		must.NoError(t, err)
		test.EqOp(t, "x", got.Name)
	})

	for name, settings := range map[string]config.ClientTLS{
		"without TLS":                      {},
		"without trusting the server's CA": {Enabled: true},
	} {
		T.Run("fails "+name, func(t *testing.T) {
			t.Parallel()

			test.Error(t, build(t, settings).Set(t.Context(), "k", &example{Name: "x"}))
		})
	}
}
