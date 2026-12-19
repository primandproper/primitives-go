package encoding

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRegisterServerEncoderDecoder(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, Config{ContentType: "application/json"})
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())

		RegisterServerEncoderDecoder(i)

		ct, err := do.Invoke[ContentType](i)
		must.NoError(t, err)
		test.NotNil(t, ct)

		sed, err := do.Invoke[ServerEncoderDecoder](i)
		must.NoError(t, err)
		test.NotNil(t, sed)
	})
}
