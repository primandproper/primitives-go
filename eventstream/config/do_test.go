package eventstreamcfg

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/eventstream"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRegisterEventStreamUpgrader(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())
		do.ProvideValue(i, &Config{Provider: ProviderSSE})

		RegisterEventStreamUpgrader(i)

		upgrader, err := do.Invoke[eventstream.EventStreamUpgrader](i)
		must.NoError(t, err)
		test.NotNil(t, upgrader)
	})
}

func TestRegisterBidirectionalEventStreamUpgrader(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())
		do.ProvideValue(i, &Config{Provider: ProviderWebSocket})

		RegisterBidirectionalEventStreamUpgrader(i)

		upgrader, err := do.Invoke[eventstream.BidirectionalEventStreamUpgrader](i)
		must.NoError(t, err)
		test.NotNil(t, upgrader)
	})
}
