package tokenscfg

import (
	"context"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestNewTokenIssuer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider:     ProviderJWT,
			Issuer:       t.Name(),
			Audience:     t.Name(),
			CurrentKeyID: "k1",
		}

		issuer, err := NewTokenIssuer(ctx, cfg, exampleKeyset())
		must.NoError(t, err)
		test.NotNil(t, issuer)
	})
}

func TestRegisterTokenIssuer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider:     ProviderJWT,
			Issuer:       t.Name(),
			Audience:     t.Name(),
			CurrentKeyID: "k1",
		}

		i := do.New()
		do.ProvideValue[context.Context](i, ctx)
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())
		do.ProvideValue(i, cfg)
		do.ProvideValue(i, exampleKeyset())

		RegisterTokenIssuer(i)

		issuer, err := do.Invoke[tokens.IssuerVerifier](i)
		must.NoError(t, err)
		test.NotNil(t, issuer)
	})
}
