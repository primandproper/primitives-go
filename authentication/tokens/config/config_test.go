package tokenscfg

import (
	"bytes"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// exampleKeyset holds two keys of the length both providers take, named k1 and k2.
func exampleKeyset() tokens.Keyset {
	return tokens.Keyset{
		"k1": bytes.Repeat([]byte{1}, signingKeyLength),
		"k2": bytes.Repeat([]byte{2}, signingKeyLength),
	}
}

func TestConfig_ValidateWithContext(T *testing.T) {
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

		must.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with missing current key ID", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider: ProviderJWT,
			Issuer:   t.Name(),
			Audience: t.Name(),
		}

		must.ErrorContains(t, cfg.ValidateWithContext(ctx), "currentKeyID")
	})

	T.Run("with invalid provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider:     "not-a-real-provider",
			Issuer:       t.Name(),
			Audience:     t.Name(),
			CurrentKeyID: "k1",
		}

		must.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with empty provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider:     "",
			Issuer:       t.Name(),
			Audience:     t.Name(),
			CurrentKeyID: "k1",
		}

		must.Error(t, cfg.ValidateWithContext(ctx))
	})
}

func TestConfig_NewTokenIssuer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		logger := loggingnoop.NewLogger()
		cfg := &Config{
			Provider:     ProviderJWT,
			Issuer:       t.Name(),
			Audience:     t.Name(),
			CurrentKeyID: "k1",
		}

		actual, err := NewTokenIssuer(t.Context(), cfg, exampleKeyset(), WithLogger(logger))
		test.NotNil(t, actual)
		test.NoError(t, err)
	})

	T.Run("with invalid provider", func(t *testing.T) {
		t.Parallel()

		logger := loggingnoop.NewLogger()
		cfg := &Config{
			Provider: "",
		}

		actual, err := NewTokenIssuer(t.Context(), cfg, exampleKeyset(), WithLogger(logger))
		test.Nil(t, actual)
		test.Error(t, err)
	})

	T.Run("with PASETO provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:     ProviderPASETO,
			Issuer:       t.Name(),
			Audience:     t.Name(),
			CurrentKeyID: "k1",
		}

		actual, err := NewTokenIssuer(t.Context(), cfg, exampleKeyset())
		must.NoError(t, err)
		test.NotNil(t, actual)
	})

	T.Run("with unknown provider returns an error", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:     "some-unknown-provider",
			Issuer:       t.Name(),
			Audience:     t.Name(),
			CurrentKeyID: "k1",
		}

		actual, err := NewTokenIssuer(t.Context(), cfg, exampleKeyset())
		test.ErrorIs(t, err, platformerrors.ErrUnknownProvider)
		test.Nil(t, actual)
	})

	T.Run("with empty provider returns an error", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:     "",
			Issuer:       t.Name(),
			Audience:     t.Name(),
			CurrentKeyID: "k1",
		}

		actual, err := NewTokenIssuer(t.Context(), cfg, exampleKeyset())
		test.Error(t, err)
		test.Nil(t, actual)
	})

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()

		actual, err := NewTokenIssuer(t.Context(), nil, exampleKeyset())
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
		test.Nil(t, actual)
	})

	for _, provider := range []string{ProviderJWT, ProviderPASETO} {
		cfg := &Config{Provider: provider, Issuer: "issuer", Audience: "audience", CurrentKeyID: "k1"}

		T.Run(provider+" rotates by changing the current key ID", func(t *testing.T) {
			t.Parallel()

			before, err := NewTokenIssuer(t.Context(), cfg, exampleKeyset())
			must.NoError(t, err)

			rotated := *cfg
			rotated.CurrentKeyID = "k2"

			after, err := NewTokenIssuer(t.Context(), &rotated, exampleKeyset())
			must.NoError(t, err)

			token, _, err := before.IssueToken(t.Context(), "subject", time.Minute, nil)
			must.NoError(t, err)

			claims, err := after.ParseToken(t.Context(), token)
			must.NoError(t, err)
			test.EqOp(t, "subject", claims.Subject())
		})

		// Each is compared with nil as an interface: a nil *jwt.Issuer narrowed to
		// a non-nil tokens.IssuerVerifier would pass a caller's nil check.
		for name, keys := range map[string]tokens.Keyset{
			"no keys":                     nil,
			"current key not in the set":  {"k2": exampleKeyset()["k2"]},
			"empty key ID":                {"k1": exampleKeyset()["k1"], "": exampleKeyset()["k2"]},
			"short key that is current":   {"k1": make([]byte, 16)},
			"short key that is retired":   {"k1": exampleKeyset()["k1"], "k0": make([]byte, 16)},
			"longer key than either uses": {"k1": make([]byte, 64)},
		} {
			T.Run(provider+" rejects "+name, func(t *testing.T) {
				t.Parallel()

				actual, err := NewTokenIssuer(t.Context(), cfg, keys)
				test.Error(t, err)
				test.True(t, actual == nil)
			})
		}
	}
}
