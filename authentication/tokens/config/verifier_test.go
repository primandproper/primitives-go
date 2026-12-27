package tokenscfg

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// exampleEd25519Keys returns two keys named k1 and k2, as an issuer takes them and
// as a verifier does.
func exampleEd25519Keys(t *testing.T) (private tokens.Keyset, public map[tokens.KeyID]ed25519.PublicKey) {
	t.Helper()

	private = tokens.Keyset{}
	public = map[tokens.KeyID]ed25519.PublicKey{}

	for id, fill := range map[tokens.KeyID]byte{"k1": 1, "k2": 2} {
		key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{fill}, ed25519.SeedSize))
		private[id] = tokens.SigningKey(key)

		half, ok := key.Public().(ed25519.PublicKey)
		must.True(t, ok)
		public[id] = half
	}

	return private, public
}

func TestVerifierConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		cfg   VerifierConfig
		valid bool
	}{
		"jwt_eddsa":          {cfg: VerifierConfig{Provider: ProviderJWTEdDSA, Issuer: "i", Audience: "a"}, valid: true},
		"paseto_public":      {cfg: VerifierConfig{Provider: ProviderPASETOPublic, Issuer: "i", Audience: "a"}, valid: true},
		"not normalized":     {cfg: VerifierConfig{Provider: " JWT_EdDSA ", Issuer: "i", Audience: "a"}, valid: true},
		"symmetric provider": {cfg: VerifierConfig{Provider: ProviderJWT, Issuer: "i", Audience: "a"}},
		"no provider":        {cfg: VerifierConfig{Issuer: "i", Audience: "a"}},
		"no issuer":          {cfg: VerifierConfig{Provider: ProviderJWTEdDSA, Audience: "a"}},
		"no audience":        {cfg: VerifierConfig{Provider: ProviderJWTEdDSA, Issuer: "i"}},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			err := tc.cfg.ValidateWithContext(t.Context())
			test.EqOp(t, tc.valid, err == nil)
		})
	}
}

func TestNewTokenVerifier(T *testing.T) {
	T.Parallel()

	for _, provider := range verifierProviders {
		cfg := &Config{Provider: provider, Issuer: "issuer", Audience: "audience", CurrentKeyID: "k1"}
		verifierCfg := &VerifierConfig{Provider: provider, Issuer: "issuer", Audience: "audience"}

		T.Run(provider+" verifies what the configured issuer mints", func(t *testing.T) {
			t.Parallel()

			private, public := exampleEd25519Keys(t)

			issuer, err := NewTokenIssuer(t.Context(), cfg, private)
			must.NoError(t, err)

			verifier, err := NewTokenVerifier(t.Context(), verifierCfg, public)
			must.NoError(t, err)

			_, canIssue := verifier.(tokens.Issuer)
			test.False(t, canIssue)

			token, _, err := issuer.IssueToken(t.Context(), "subject", time.Minute, nil)
			must.NoError(t, err)

			for _, parser := range []tokens.Verifier{issuer, verifier} {
				claims, parseErr := parser.ParseToken(t.Context(), token)
				must.NoError(t, parseErr)
				test.EqOp(t, "subject", claims.Subject())
			}
		})

		// Compared with nil as interfaces, as in TestConfig_NewTokenIssuer.
		T.Run(provider+" rejects unusable keys", func(t *testing.T) {
			t.Parallel()

			private, public := exampleEd25519Keys(t)

			for name, keys := range map[string]tokens.Keyset{
				"no keys":                nil,
				"symmetric keys":         exampleKeyset(),
				"a public key":           {"k1": tokens.SigningKey(public["k1"])},
				"current not in the set": {"k2": private["k2"]},
				"mismatched halves":      {"k1": make([]byte, ed25519.PrivateKeySize)},
			} {
				issuer, err := NewTokenIssuer(t.Context(), cfg, keys)
				test.Error(t, err, test.Sprint(name))
				test.True(t, issuer == nil, test.Sprint(name))
			}

			for name, keys := range map[string]map[tokens.KeyID]ed25519.PublicKey{
				"no keys":       nil,
				"a private key": {"k1": ed25519.PublicKey(private["k1"])},
			} {
				verifier, err := NewTokenVerifier(t.Context(), verifierCfg, keys)
				test.Error(t, err, test.Sprint(name))
				test.True(t, verifier == nil, test.Sprint(name))
			}
		})
	}

	T.Run("symmetric and unknown providers", func(t *testing.T) {
		t.Parallel()

		_, public := exampleEd25519Keys(t)

		for _, provider := range []string{ProviderJWT, ProviderPASETO, "some-unknown-provider", ""} {
			verifier, err := NewTokenVerifier(t.Context(), &VerifierConfig{Provider: provider, Issuer: "i", Audience: "a"}, public)
			test.ErrorIs(t, err, platformerrors.ErrUnknownProvider)
			test.True(t, verifier == nil)
		}
	})

	T.Run("invalid config", func(t *testing.T) {
		t.Parallel()

		_, public := exampleEd25519Keys(t)

		verifier, err := NewTokenVerifier(t.Context(), &VerifierConfig{Provider: ProviderJWTEdDSA, Issuer: "i"}, public)
		test.ErrorContains(t, err, "audience")
		test.True(t, verifier == nil)
	})

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()

		verifier, err := NewTokenVerifier(t.Context(), nil, nil)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
		test.True(t, verifier == nil)
	})
}

func TestRegisterTokenVerifier(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		_, public := exampleEd25519Keys(t)

		i := do.New()
		do.ProvideValue[context.Context](i, t.Context())
		do.ProvideValue(i, &VerifierConfig{Provider: ProviderPASETOPublic, Issuer: "issuer", Audience: "audience"})
		do.ProvideValue(i, public)

		RegisterTokenVerifier(i)

		verifier, err := do.Invoke[tokens.Verifier](i)
		must.NoError(t, err)
		test.NotNil(t, verifier)
	})
}
