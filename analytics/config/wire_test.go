package analyticscfg

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/analytics/segment"
	"github.com/primandproper/primitives-go/v3/config"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"

	"github.com/shoenig/test/must"
)

func TestNewCollector(T *testing.T) {
	T.Parallel()

	T.Run("noop", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{Provider: ProviderNoop}
		logger := loggingnoop.NewLogger()

		actual, err := NewEventReporter(ctx, cfg, WithLogger(logger))
		must.NoError(t, err)
		must.NotNil(t, actual)
	})

	T.Run("with segment", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider: ProviderSegment,
			Segment: &segment.Config{
				APIToken: config.Secret(t.Name()),
			},
		}
		logger := loggingnoop.NewLogger()

		actual, err := NewEventReporter(ctx, cfg, WithLogger(logger))
		must.NoError(t, err)
		must.NotNil(t, actual)
	})
}
