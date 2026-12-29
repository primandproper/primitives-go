package partitionedcfg

import (
	"testing"

	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/circuitbreaking/partitioned"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

//nolint:paralleltest // race condition in the core circuit breaker library, I think?
func TestRegisterKeyedCircuitBreaker(T *testing.T) {
	T.Run("standard", func(t *testing.T) {
		cfg := &Config{
			Base: circuitbreakingcfg.Config{Name: t.Name()},
			Keys: []string{"123"},
		}

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[metrics.Provider](i, metricsnoop.NewMetricsProvider())
		do.ProvideValue(i, cfg)

		RegisterKeyedCircuitBreaker(i)

		cb, err := do.Invoke[partitioned.KeyedCircuitBreaker](i)
		must.NoError(t, err)
		test.NotNil(t, cb)
	})
}
