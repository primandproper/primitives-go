package messagequeuecfg

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRegisterMessageQueue(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())
		do.ProvideValue[metrics.Provider](i, nil)
		do.ProvideValue(i, &Config{
			Consumer:  MessageQueueConfig{Provider: ProviderNoop},
			Publisher: MessageQueueConfig{Provider: ProviderNoop},
		})

		RegisterMessageQueue(i)

		consumer, err := do.Invoke[messagequeue.ConsumerProvider](i)
		must.NoError(t, err)
		test.NotNil(t, consumer)

		publisher, err := do.Invoke[messagequeue.PublisherProvider](i)
		must.NoError(t, err)
		test.NotNil(t, publisher)
	})
}
