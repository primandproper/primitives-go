package redis

import (
	"fmt"
	"testing"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/internal/testcerts"
	"github.com/primandproper/primitives-go/v3/testutils/containers"
	"github.com/primandproper/primitives-go/v3/testutils/containers/redistest"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRateLimiter_Container_TLS(T *testing.T) {
	T.Parallel()
	containers.SkipIfNotRunning(T)

	certs := testcerts.New(T)
	address := redistest.Address(T, redistest.Start(T, redistest.WithTLS(certs.Certificate, certs.Key)))
	trusted := config.ClientTLS{Enabled: true, CAFile: certs.CAFile}

	build := func(t *testing.T, settings config.ClientTLS) *RateLimiter {
		t.Helper()

		l, err := NewRedisRateLimiter(t.Context(), Config{Name: "tls", Addresses: []string{address}, TLS: settings, DB: 1}, 1, 1)
		must.NoError(t, err)
		t.Cleanup(func() { _ = l.Close() })

		return l
	}

	T.Run("limits with TLS", func(t *testing.T) {
		t.Parallel()

		decision, err := build(t, trusted).Allow(t.Context(), "k")
		must.NoError(t, err)
		test.True(t, decision.Allowed)
	})

	for name, settings := range map[string]config.ClientTLS{
		"without TLS":                      {},
		"without trusting the server's CA": {Enabled: true},
	} {
		T.Run("fails "+name, func(t *testing.T) {
			t.Parallel()

			_, err := build(t, settings).Allow(t.Context(), "k")
			test.Error(t, err)
		})
	}
}

// TestRateLimiter_Container_Cluster reaches a cluster through one of its two
// nodes, which holds only some of the keys.
func TestRateLimiter_Container_Cluster(T *testing.T) {
	T.Parallel()

	seed := redistest.StartCluster(T)[:1]

	// Enough keys that both nodes hold some.
	allowAll := func(t *testing.T, cluster bool) error {
		t.Helper()

		l, err := NewRedisRateLimiter(t.Context(), Config{Name: "cluster", Addresses: seed, Cluster: cluster}, 0.01, 1)
		must.NoError(t, err)
		t.Cleanup(func() { _ = l.Close() })

		for i := range 20 {
			if _, err = l.Allow(t.Context(), fmt.Sprintf("%s-%d", t.Name(), i)); err != nil {
				return err
			}
		}

		return nil
	}

	T.Run("limits keys on every node when declared", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, allowAll(t, true))
	})

	T.Run("is refused with MOVED when not", func(t *testing.T) {
		t.Parallel()

		test.ErrorContains(t, allowAll(t, false), "MOVED")
	})
}
