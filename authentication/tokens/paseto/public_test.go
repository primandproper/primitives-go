package paseto

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"

	"aidanwoods.dev/go-paseto"
	"github.com/golang-jwt/jwt/v5"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

type issueTokenProbe struct{}

func (issueTokenProbe) IssueToken() {}

// PublicVerifier has no IssueToken method. If it gained one, the selector below
// would be ambiguous and this would not compile.
var _ = struct {
	issueTokenProbe
	*PublicVerifier
}.IssueToken

var (
	edKey1 = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize))
	edKey2 = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{2}, ed25519.SeedSize))
)

type (
	privateKeyset = map[tokens.KeyID]ed25519.PrivateKey
	publicKeyset  = map[tokens.KeyID]ed25519.PublicKey
)

func publicHalf(t *testing.T, key ed25519.PrivateKey) ed25519.PublicKey {
	t.Helper()

	public, ok := key.Public().(ed25519.PublicKey)
	must.True(t, ok)

	return public
}

// newPublicIssuer and newPublicVerifier use the issuer and audience
// newRotationIssuer does, so that only keys and protocols differ.
func newPublicIssuer(t *testing.T, current tokens.KeyID, keys privateKeyset) *PublicIssuer {
	t.Helper()

	s, err := NewPublicIssuer("platform-test", "rotation", current, keys)
	must.NoError(t, err)

	return s
}

func newPublicVerifier(t *testing.T, keys publicKeyset, opts ...Option) *PublicVerifier {
	t.Helper()

	v, err := NewPublicVerifier("platform-test", "rotation", keys, opts...)
	must.NoError(t, err)

	return v
}

// publicFooterOf reads a v4.public token's footer without verifying anything.
func publicFooterOf(t *testing.T, token string) string {
	t.Helper()

	footer, err := paseto.NewParserWithoutExpiryCheck().UnsafeParseFooter(paseto.V4Public, token)
	must.NoError(t, err)

	return string(footer)
}

// signPublic signs claims under edKey1 with the given footer and none of the
// package's own checks.
func signPublic(t *testing.T, footer string, claims map[string]any) string {
	t.Helper()

	token, err := paseto.MakeToken(claims, []byte(footer))
	must.NoError(t, err)

	key, err := paseto.NewV4AsymmetricSecretKeyFromEd25519(edKey1)
	must.NoError(t, err)

	return token.V4Sign(key, implicitAssertion("platform-test", "rotation"))
}

// publicParsers are both types that parse v4.public tokens, holding the same key k1.
func publicParsers(t *testing.T) map[string]tokens.Verifier {
	t.Helper()

	return map[string]tokens.Verifier{
		"issuer":   newPublicIssuer(t, "k1", privateKeyset{"k1": edKey1}),
		"verifier": newPublicVerifier(t, publicKeyset{"k1": publicHalf(t, edKey1)}),
	}
}

func TestPublicIssuer_IssueToken(T *testing.T) {
	T.Parallel()

	T.Run("a verifier holding only the public key parses the token", func(t *testing.T) {
		t.Parallel()

		token, jti, err := newPublicIssuer(t, "k1", privateKeyset{"k1": edKey1}).
			IssueToken(t.Context(), exampleSubject, exampleExpiry, map[string]any{"account_id": "account_123"})
		must.NoError(t, err)
		test.StrHasPrefix(t, "v4.public.", token)
		test.EqOp(t, "k1", publicFooterOf(t, token))

		for name, parser := range publicParsers(t) {
			claims, parseErr := parser.ParseToken(t.Context(), token)
			must.NoError(t, parseErr, must.Sprint(name))
			test.EqOp(t, exampleSubject, claims.Subject())
			test.EqOp(t, jti, claims.JTI())

			account, ok := claims.GetString("account_id")
			test.True(t, ok)
			test.EqOp(t, "account_123", account)
		}
	})

	T.Run("rejects every reserved claim", func(t *testing.T) {
		t.Parallel()

		s := newPublicIssuer(t, "k1", privateKeyset{"k1": edKey1})

		for claim := range tokens.ReservedClaimKeys {
			token, _, err := s.IssueToken(t.Context(), exampleSubject, exampleExpiry, map[string]any{claim: "x"})
			test.ErrorIs(t, err, tokens.ErrReservedClaim)
			test.EqOp(t, "", token)
		}
	})

	T.Run("defaults the expiry and backdates nbf", func(t *testing.T) {
		t.Parallel()

		s := newPublicIssuer(t, "k1", privateKeyset{"k1": edKey1})
		before := time.Now().Truncate(time.Second)

		token, _, err := s.IssueToken(t.Context(), exampleSubject, 0, nil)
		must.NoError(t, err)

		claims, err := s.ParseToken(t.Context(), token)
		must.NoError(t, err)

		raw, ok := claims.GetString("nbf")
		must.True(t, ok)
		nbf, err := time.Parse(time.RFC3339, raw)
		must.NoError(t, err)

		test.Between(t, 0, claims.ExpiresAt().Sub(before.Add(10*time.Minute)), 30*time.Second)
		test.Between(t, 0, nbf.Sub(before.Add(-time.Minute)), 30*time.Second)
	})
}

func TestPublic_ParseToken(T *testing.T) {
	T.Parallel()

	valid := func(t *testing.T) map[string]any {
		t.Helper()
		return validClaims(newRotationIssuer(t, "k1", tokens.Keyset{"k1": rotationKey1}))
	}

	T.Run("validates claims", func(t *testing.T) {
		t.Parallel()

		for name, tc := range map[string]struct {
			mutate func(map[string]any)
			want   error
		}{
			"valid":          {mutate: func(map[string]any) {}},
			"expired":        {mutate: func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour) }, want: tokens.ErrTokenExpired},
			"no exp":         {mutate: func(c map[string]any) { delete(c, "exp") }, want: tokens.ErrTokenExpired},
			"not yet valid":  {mutate: func(c map[string]any) { c["nbf"] = time.Now().Add(time.Hour) }, want: tokens.ErrTokenNotYetValid},
			"wrong audience": {mutate: func(c map[string]any) { c["aud"] = "other" }, want: tokens.ErrInvalidAudience},
			"wrong issuer":   {mutate: func(c map[string]any) { c["iss"] = "other" }, want: tokens.ErrInvalidIssuer},
		} {
			raw := valid(t)
			tc.mutate(raw)
			token := signPublic(t, "k1", raw)

			for parserName, parser := range publicParsers(t) {
				claims, err := parser.ParseToken(t.Context(), token)
				if tc.want == nil {
					test.NoError(t, err)
					continue
				}

				test.ErrorIs(t, err, tc.want, test.Sprintf("%s: %s", parserName, name))
				test.Nil(t, claims)
			}
		}
	})

	T.Run("rejects a token with no footer", func(t *testing.T) {
		t.Parallel()

		for _, parser := range publicParsers(t) {
			_, err := parser.ParseToken(t.Context(), signPublic(t, "", valid(t)))
			test.ErrorIs(t, err, tokens.ErrUnknownKeyID)
		}
	})

	// The issuer and audience are signed over, so this never reaches the claims.
	T.Run("rejects a token minted for another audience", func(t *testing.T) {
		t.Parallel()

		other, err := NewPublicIssuer("platform-test", "other", "k1", privateKeyset{"k1": edKey1})
		must.NoError(t, err)

		token := mustIssue(t, other)
		for _, parser := range publicParsers(t) {
			_, err = parser.ParseToken(t.Context(), token)
			test.ErrorContains(t, err, "parsing PASETO token")
			test.False(t, errors.Is(err, tokens.ErrInvalidAudience))
		}
	})

	// The public key is public, so if its bytes were ever used as a v4.local key
	// anyone could mint. The first check is that the token is good on those terms.
	T.Run("rejects a v4.local token whose key is the public key", func(t *testing.T) {
		t.Parallel()

		local := newRotationIssuer(t, "k1", tokens.Keyset{"k1": tokens.SigningKey(publicHalf(t, edKey1))})
		token := mustIssue(t, local)

		_, err := local.ParseToken(t.Context(), token)
		must.NoError(t, err)

		for _, candidate := range []string{token, strings.Replace(token, "v4.local.", "v4.public.", 1)} {
			for _, parser := range publicParsers(t) {
				claims, parseErr := parser.ParseToken(t.Context(), candidate)
				test.ErrorContains(t, parseErr, "parsing PASETO token")
				test.Nil(t, claims)
			}
		}
	})

	T.Run("the v4.local issuer rejects a v4.public token", func(t *testing.T) {
		t.Parallel()

		// Its key is the public key that verifies the token.
		s := newRotationIssuer(t, "k1", tokens.Keyset{"k1": tokens.SigningKey(publicHalf(t, edKey1))})
		token := mustIssue(t, newPublicIssuer(t, "k1", privateKeyset{"k1": edKey1}))

		for _, candidate := range []string{token, strings.Replace(token, "v4.public.", "v4.local.", 1)} {
			claims, err := s.ParseToken(t.Context(), candidate)
			test.ErrorContains(t, err, "parsing PASETO token")
			test.Nil(t, claims)
		}
	})

	// PASETO has no unsecured form, so these are the nearest things to one: a JWT
	// with alg none, and a payload whose signature is missing or blank.
	T.Run("every parser rejects an unsigned token", func(t *testing.T) {
		t.Parallel()

		unsignedJWT := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims(valid(t)))
		unsignedJWT.Header["kid"] = "k1"
		none, err := unsignedJWT.SignedString(jwt.UnsafeAllowNoneSignatureType)
		must.NoError(t, err)

		payload, err := json.Marshal(valid(t))
		must.NoError(t, err)

		footer := "." + base64.RawURLEncoding.EncodeToString([]byte("k1"))
		missing := base64.RawURLEncoding.EncodeToString(payload) + footer
		blank := base64.RawURLEncoding.EncodeToString(append(payload, make([]byte, ed25519.SignatureSize)...)) + footer

		parsers := publicParsers(t)
		parsers["local"] = newRotationIssuer(t, "k1", tokens.Keyset{"k1": rotationKey1})

		for _, token := range []string{
			none,
			"v4.public." + missing, "v4.public." + blank, "v4.public." + footer,
			"v4.local." + missing, "v4.local." + blank, "v4.local." + footer,
		} {
			for _, parser := range parsers {
				claims, parseErr := parser.ParseToken(t.Context(), token)
				test.ErrorContains(t, parseErr, "parsing PASETO token")
				test.Nil(t, claims)
			}
		}
	})

	T.Run("rejects a token signed by another key", func(t *testing.T) {
		t.Parallel()

		token := mustIssue(t, newPublicIssuer(t, "k1", privateKeyset{"k1": edKey2}))

		for _, parser := range publicParsers(t) {
			claims, err := parser.ParseToken(t.Context(), token)
			test.ErrorContains(t, err, "parsing PASETO token")
			test.Nil(t, claims)
		}
	})

	T.Run("observes a failure", func(t *testing.T) {
		t.Parallel()

		v := newPublicVerifier(t, publicKeyset{"k1": publicHalf(t, edKey1)})
		obs := observability.NewRecordingObserver()
		v.o11y = obs

		_, err := v.ParseToken(t.Context(), "nonsense")
		test.Error(t, err)
		must.SliceLen(t, 1, obs.ObservedOperationWithKeys(t).Errors)
	})
}

func TestPublic_rotation(T *testing.T) {
	T.Parallel()

	T.Run("a token parses until its key is removed", func(t *testing.T) {
		t.Parallel()

		oldToken := mustIssue(t, newPublicIssuer(t, "k1", privateKeyset{"k1": edKey1, "k2": edKey2}))
		rotated := newPublicIssuer(t, "k2", privateKeyset{"k1": edKey1, "k2": edKey2})
		newToken := mustIssue(t, rotated)
		test.EqOp(t, "k2", publicFooterOf(t, newToken))

		for _, parser := range []tokens.Verifier{
			rotated,
			newPublicVerifier(t, publicKeyset{"k1": publicHalf(t, edKey1), "k2": publicHalf(t, edKey2)}),
		} {
			for _, token := range []string{oldToken, newToken} {
				_, err := parser.ParseToken(t.Context(), token)
				test.NoError(t, err)
			}
		}

		for _, parser := range []tokens.Verifier{
			newPublicIssuer(t, "k2", privateKeyset{"k2": edKey2}),
			newPublicVerifier(t, publicKeyset{"k2": publicHalf(t, edKey2)}),
		} {
			claims, err := parser.ParseToken(t.Context(), oldToken)
			test.ErrorIs(t, err, tokens.ErrUnknownKeyID)
			test.Nil(t, claims)
		}
	})

	T.Run("renaming a token's key fails authentication", func(t *testing.T) {
		t.Parallel()

		v := newPublicVerifier(t, publicKeyset{"k1": publicHalf(t, edKey1), "k2": publicHalf(t, edKey1)})
		token := mustIssue(t, newPublicIssuer(t, "k1", privateKeyset{"k1": edKey1}))

		_, err := v.ParseToken(t.Context(), renameKey(t, token, "k2"))
		test.ErrorContains(t, err, "parsing PASETO token")
	})

	T.Run("later changes to the caller's keys have no effect", func(t *testing.T) {
		t.Parallel()

		private := bytes.Clone(edKey1)
		public := bytes.Clone(publicHalf(t, edKey1))
		s := newPublicIssuer(t, "k1", privateKeyset{"k1": private})
		v := newPublicVerifier(t, publicKeyset{"k1": public})

		clear(private)
		clear(public)

		token := mustIssue(t, s)
		for _, parser := range []tokens.Verifier{s, v} {
			_, err := parser.ParseToken(t.Context(), token)
			test.NoError(t, err)
		}
	})
}

func TestNewPublicIssuer_rejectsUnusableKeys(T *testing.T) {
	T.Parallel()

	mismatched := bytes.Clone(edKey1)
	copy(mismatched[ed25519.SeedSize:], edKey2[ed25519.SeedSize:])

	for name, tc := range map[string]struct {
		want    error
		keys    privateKeyset
		current tokens.KeyID
	}{
		"no keys":                {current: "k1", want: platformerrors.ErrEmptyInputParameter},
		"current not in the set": {current: "k2", keys: privateKeyset{"k1": edKey1}, want: platformerrors.ErrUnrecognizedInputValue},
		"empty current":          {keys: privateKeyset{"k1": edKey1}, want: platformerrors.ErrEmptyInputParameter},
		"empty key ID":           {current: "k1", keys: privateKeyset{"k1": edKey1, "": edKey2}, want: platformerrors.ErrEmptyInputParameter},
		"a seed":                 {current: "k1", keys: privateKeyset{"k1": edKey1.Seed()}, want: platformerrors.ErrUnrecognizedInputValue},
		"empty key not current":  {current: "k1", keys: privateKeyset{"k1": edKey1, "k0": nil}, want: platformerrors.ErrEmptyInputParameter},
		"mismatched halves":      {current: "k1", keys: privateKeyset{"k1": mismatched}, want: platformerrors.ErrUnrecognizedInputValue},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			s, err := NewPublicIssuer("platform-test", t.Name(), tc.current, tc.keys)
			test.ErrorIs(t, err, tc.want)
			test.Nil(t, s)
		})
	}
}

func TestNewPublicVerifier_rejectsUnusableKeys(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		want error
		keys publicKeyset
	}{
		"no keys":       {want: platformerrors.ErrEmptyInputParameter},
		"empty key ID":  {keys: publicKeyset{"": ed25519.PublicKey(edKey1[32:])}, want: platformerrors.ErrEmptyInputParameter},
		"empty key":     {keys: publicKeyset{"k1": nil}, want: platformerrors.ErrEmptyInputParameter},
		"a private key": {keys: publicKeyset{"k1": ed25519.PublicKey(edKey1)}, want: platformerrors.ErrUnrecognizedInputValue},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			v, err := NewPublicVerifier("platform-test", t.Name(), tc.keys)
			test.ErrorIs(t, err, tc.want)
			test.Nil(t, v)
		})
	}
}

func TestPublicVerifier_countsParsesPerKey(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		reader := sdkmetric.NewManualReader()
		provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		v := newPublicVerifier(t, publicKeyset{"k1": publicHalf(t, edKey1)},
			WithMetricsProvider(meteredProvider{Provider: metricsnoop.NewMetricsProvider(), meter: provider.Meter("test")}))

		for _, token := range []string{
			mustIssue(t, newPublicIssuer(t, "k1", privateKeyset{"k1": edKey1})),
			mustIssue(t, newPublicIssuer(t, "k1", privateKeyset{"k1": edKey2})),
			mustIssue(t, newPublicIssuer(t, "stranger", privateKeyset{"stranger": edKey1})),
		} {
			_, _ = v.ParseToken(t.Context(), token)
		}

		var data metricdata.ResourceMetrics
		must.NoError(t, reader.Collect(t.Context(), &data))

		test.Eq(t, map[string]int64{"k1": 2, "": 1}, countsByKey(t, &data, "paseto_public_verifier_parse_requests"))
		test.Eq(t, map[string]int64{"k1": 1, "": 1}, countsByKey(t, &data, "paseto_public_verifier_parse_errors"))
	})
}
