package analyticscfg

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/analytics"
	"github.com/primandproper/primitives-go/v3/analytics/segment"
	"github.com/primandproper/primitives-go/v3/config"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRegisterEventReporter(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue(i, loggingnoop.NewLogger())
		do.ProvideValue(i, tracingnoop.NewTracerProvider())
		do.ProvideValue[metrics.Provider](i, metricsnoop.NewMetricsProvider())
		do.ProvideValue(i, &Config{
			Provider: ProviderSegment,
			Segment:  &segment.Config{APIToken: config.Secret(t.Name())},
		})

		RegisterEventReporter(i)

		reporter, err := do.Invoke[analytics.EventReporter](i)
		must.NoError(t, err)
		test.NotNil(t, reporter)
	})
}
