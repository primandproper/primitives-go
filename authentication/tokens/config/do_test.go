package tokenscfg

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"
	"github.com/primandproper/primitives-go/v3/random"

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
			Provider:                ProviderJWT,
			Issuer:                  t.Name(),
			Audience:                t.Name(),
			Base64EncodedSigningKey: config.Secret(base64.URLEncoding.EncodeToString(random.MustGenerateRawBytes(ctx, 32))),
		}

		issuer, err := NewTokenIssuer(ctx, cfg)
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
			Provider:                ProviderJWT,
			Issuer:                  t.Name(),
			Audience:                t.Name(),
			Base64EncodedSigningKey: config.Secret(base64.URLEncoding.EncodeToString(random.MustGenerateRawBytes(ctx, 32))),
		}

		i := do.New()
		do.ProvideValue[context.Context](i, ctx)
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())
		do.ProvideValue(i, cfg)

		RegisterTokenIssuer(i)

		issuer, err := do.Invoke[tokens.Issuer](i)
		must.NoError(t, err)
		test.NotNil(t, issuer)
	})
}
