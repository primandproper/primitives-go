package jwt

import (
	"bytes"
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"

	"github.com/golang-jwt/jwt/v5"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

type issueTokenProbe struct{}

func (issueTokenProbe) IssueToken() {}

// EdDSAVerifier has no IssueToken method. If it gained one, the selector below
// would be ambiguous and this would not compile.
var _ = struct {
	issueTokenProbe
	*EdDSAVerifier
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

// newEdDSAIssuer and newEdDSAVerifier use the issuer and audience
// newRotationIssuer does, so that only keys and algorithms differ.
func newEdDSAIssuer(t *testing.T, current tokens.KeyID, keys privateKeyset) *EdDSAIssuer {
	t.Helper()

	s, err := NewEdDSAIssuer("platform-test", "rotation", current, keys)
	must.NoError(t, err)

	return s
}

func newEdDSAVerifier(t *testing.T, keys publicKeyset, opts ...Option) *EdDSAVerifier {
	t.Helper()

	v, err := NewEdDSAVerifier("platform-test", "rotation", keys, opts...)
	must.NoError(t, err)

	return v
}

// signWith signs claims naming k1, with none of the package's own checks.
func signWith(t *testing.T, method jwt.SigningMethod, key any, claims jwt.MapClaims) string {
	t.Helper()

	token := jwt.NewWithClaims(method, claims)
	token.Header["kid"] = "k1"

	tokenString, err := token.SignedString(key)
	must.NoError(t, err)

	return tokenString
}

// edDSAParsers are both types that parse EdDSA tokens, holding the same key k1.
func edDSAParsers(t *testing.T) map[string]tokens.Verifier {
	t.Helper()

	return map[string]tokens.Verifier{
		"issuer":   newEdDSAIssuer(t, "k1", privateKeyset{"k1": edKey1}),
		"verifier": newEdDSAVerifier(t, publicKeyset{"k1": publicHalf(t, edKey1)}),
	}
}

func TestEdDSAIssuer_IssueToken(T *testing.T) {
	T.Parallel()

	T.Run("a verifier holding only the public key parses the token", func(t *testing.T) {
		t.Parallel()

		token, jti, err := newEdDSAIssuer(t, "k1", privateKeyset{"k1": edKey1}).
			IssueToken(t.Context(), exampleSubject, exampleExpiry, map[string]any{"account_id": "account_123"})
		must.NoError(t, err)
		test.Eq(t, map[string]any{"alg": "EdDSA", "typ": "JWT", "kid": "k1"}, headerOf(t, token))

		for name, parser := range edDSAParsers(t) {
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

		s := newEdDSAIssuer(t, "k1", privateKeyset{"k1": edKey1})

		for claim := range tokens.ReservedClaimKeys {
			token, _, err := s.IssueToken(t.Context(), exampleSubject, exampleExpiry, map[string]any{claim: "x"})
			test.ErrorIs(t, err, tokens.ErrReservedClaim)
			test.EqOp(t, "", token)
		}
	})

	T.Run("defaults the expiry and backdates nbf", func(t *testing.T) {
		t.Parallel()

		s := newEdDSAIssuer(t, "k1", privateKeyset{"k1": edKey1})
		before := time.Now().Truncate(time.Second)

		token, _, err := s.IssueToken(t.Context(), exampleSubject, 0, nil)
		must.NoError(t, err)

		claims, err := s.ParseToken(t.Context(), token)
		must.NoError(t, err)

		nbf, ok := claims.Get("nbf")
		must.True(t, ok)
		nbfSeconds, ok := nbf.(float64)
		must.True(t, ok)

		test.Between(t, 0, claims.ExpiresAt().Sub(before.Add(10*time.Minute)), 30*time.Second)
		test.Between(t, 0, time.Unix(int64(nbfSeconds), 0).Sub(before.Add(-time.Minute)), 30*time.Second)
	})
}

func TestEdDSA_ParseToken(T *testing.T) {
	T.Parallel()

	valid := func(t *testing.T) jwt.MapClaims {
		t.Helper()
		return validJWTClaims(newRotationIssuer(t, "k1", tokens.Keyset{"k1": rotationKey1}))
	}

	T.Run("validates claims", func(t *testing.T) {
		t.Parallel()

		for name, tc := range map[string]struct {
			mutate func(jwt.MapClaims)
			want   error
		}{
			"valid":          {mutate: func(jwt.MapClaims) {}},
			"expired":        {mutate: func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, want: tokens.ErrTokenExpired},
			"no exp":         {mutate: func(c jwt.MapClaims) { delete(c, "exp") }, want: jwt.ErrTokenRequiredClaimMissing},
			"not yet valid":  {mutate: func(c jwt.MapClaims) { c["nbf"] = time.Now().Add(time.Hour).Unix() }, want: tokens.ErrTokenNotYetValid},
			"wrong audience": {mutate: func(c jwt.MapClaims) { c["aud"] = "other" }, want: tokens.ErrInvalidAudience},
			"wrong issuer":   {mutate: func(c jwt.MapClaims) { c["iss"] = "other" }, want: tokens.ErrInvalidIssuer},
		} {
			raw := valid(t)
			tc.mutate(raw)
			token := signWith(t, jwt.SigningMethodEdDSA, edKey1, raw)

			for parserName, parser := range edDSAParsers(t) {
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

	// The public key is public, so if its bytes were ever used as an HMAC secret
	// anyone could mint. The signature on each of these is correct on those terms.
	T.Run("rejects an HMAC token whose secret is the public key", func(t *testing.T) {
		t.Parallel()

		for _, method := range []*jwt.SigningMethodHMAC{jwt.SigningMethodHS256, jwt.SigningMethodHS384, jwt.SigningMethodHS512} {
			token := signWith(t, method, []byte(publicHalf(t, edKey1)), valid(t))

			for _, parser := range edDSAParsers(t) {
				claims, err := parser.ParseToken(t.Context(), token)
				test.ErrorContains(t, err, "unexpected signing method")
				test.Nil(t, claims)
			}
		}
	})

	T.Run("the HMAC issuer rejects an EdDSA token", func(t *testing.T) {
		t.Parallel()

		// Its secret is the public key that verifies the token.
		s := newRotationIssuer(t, "k1", tokens.Keyset{"k1": tokens.SigningKey(publicHalf(t, edKey1))})

		claims, err := s.ParseToken(t.Context(), mustIssue(t, newEdDSAIssuer(t, "k1", privateKeyset{"k1": edKey1})))
		test.ErrorContains(t, err, "unexpected signing method")
		test.Nil(t, claims)
	})

	T.Run("every parser rejects alg none", func(t *testing.T) {
		t.Parallel()

		token := signWith(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, valid(t))

		parsers := edDSAParsers(t)
		parsers["hmac"] = newRotationIssuer(t, "k1", tokens.Keyset{"k1": rotationKey1})

		for _, parser := range parsers {
			claims, err := parser.ParseToken(t.Context(), token)
			test.ErrorContains(t, err, "unexpected signing method")
			test.Nil(t, claims)
		}
	})

	T.Run("rejects a token signed by another key", func(t *testing.T) {
		t.Parallel()

		token := mustIssue(t, newEdDSAIssuer(t, "k1", privateKeyset{"k1": edKey2}))

		for _, parser := range edDSAParsers(t) {
			claims, err := parser.ParseToken(t.Context(), token)
			test.ErrorIs(t, err, jwt.ErrTokenSignatureInvalid)
			test.Nil(t, claims)
		}
	})

	T.Run("observes a failure", func(t *testing.T) {
		t.Parallel()

		v := newEdDSAVerifier(t, publicKeyset{"k1": publicHalf(t, edKey1)})
		obs := observability.NewRecordingObserver()
		v.o11y = obs

		_, err := v.ParseToken(t.Context(), "nonsense")
		test.ErrorIs(t, err, jwt.ErrTokenMalformed)
		must.SliceLen(t, 1, obs.ObservedOperationWithKeys(t).Errors)
	})
}

func TestEdDSA_rotation(T *testing.T) {
	T.Parallel()

	T.Run("a token parses until its key is removed", func(t *testing.T) {
		t.Parallel()

		oldToken := mustIssue(t, newEdDSAIssuer(t, "k1", privateKeyset{"k1": edKey1, "k2": edKey2}))
		rotated := newEdDSAIssuer(t, "k2", privateKeyset{"k1": edKey1, "k2": edKey2})
		newToken := mustIssue(t, rotated)
		test.EqOp(t, "k2", kidOf(t, newToken))

		for _, parser := range []tokens.Verifier{
			rotated,
			newEdDSAVerifier(t, publicKeyset{"k1": publicHalf(t, edKey1), "k2": publicHalf(t, edKey2)}),
		} {
			for _, token := range []string{oldToken, newToken} {
				_, err := parser.ParseToken(t.Context(), token)
				test.NoError(t, err)
			}
		}

		for _, parser := range []tokens.Verifier{
			newEdDSAIssuer(t, "k2", privateKeyset{"k2": edKey2}),
			newEdDSAVerifier(t, publicKeyset{"k2": publicHalf(t, edKey2)}),
		} {
			claims, err := parser.ParseToken(t.Context(), oldToken)
			test.ErrorIs(t, err, tokens.ErrUnknownKeyID)
			test.Nil(t, claims)
		}
	})

	T.Run("renaming a token's key fails authentication", func(t *testing.T) {
		t.Parallel()

		v := newEdDSAVerifier(t, publicKeyset{"k1": publicHalf(t, edKey1), "k2": publicHalf(t, edKey1)})
		token := mustIssue(t, newEdDSAIssuer(t, "k1", privateKeyset{"k1": edKey1}))

		_, err := v.ParseToken(t.Context(), renameKey(t, token, "k2"))
		test.ErrorIs(t, err, jwt.ErrTokenSignatureInvalid)
	})

	T.Run("later changes to the caller's keys have no effect", func(t *testing.T) {
		t.Parallel()

		private := bytes.Clone(edKey1)
		public := bytes.Clone(publicHalf(t, edKey1))
		s := newEdDSAIssuer(t, "k1", privateKeyset{"k1": private})
		v := newEdDSAVerifier(t, publicKeyset{"k1": public})

		clear(private)
		clear(public)

		token := mustIssue(t, s)
		for _, parser := range []tokens.Verifier{s, v} {
			_, err := parser.ParseToken(t.Context(), token)
			test.NoError(t, err)
		}
	})
}

func TestNewEdDSAIssuer_rejectsUnusableKeys(T *testing.T) {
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

			s, err := NewEdDSAIssuer("platform-test", t.Name(), tc.current, tc.keys)
			test.ErrorIs(t, err, tc.want)
			test.Nil(t, s)
		})
	}
}

func TestNewEdDSAVerifier_rejectsUnusableKeys(T *testing.T) {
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

			v, err := NewEdDSAVerifier("platform-test", t.Name(), tc.keys)
			test.ErrorIs(t, err, tc.want)
			test.Nil(t, v)
		})
	}
}

func TestEdDSAVerifier_countsParsesPerKey(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		reader := sdkmetric.NewManualReader()
		provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		v := newEdDSAVerifier(t, publicKeyset{"k1": publicHalf(t, edKey1)},
			WithMetricsProvider(meteredProvider{Provider: metricsnoop.NewMetricsProvider(), meter: provider.Meter("test")}))

		for _, token := range []string{
			mustIssue(t, newEdDSAIssuer(t, "k1", privateKeyset{"k1": edKey1})),
			mustIssue(t, newEdDSAIssuer(t, "k1", privateKeyset{"k1": edKey2})),
			mustIssue(t, newEdDSAIssuer(t, "stranger", privateKeyset{"stranger": edKey1})),
		} {
			_, _ = v.ParseToken(t.Context(), token)
		}

		var data metricdata.ResourceMetrics
		must.NoError(t, reader.Collect(t.Context(), &data))

		test.Eq(t, map[string]int64{"k1": 2, "": 1}, countsByKey(t, &data, "jwt_eddsa_verifier_parse_requests"))
		test.Eq(t, map[string]int64{"k1": 1, "": 1}, countsByKey(t, &data, "jwt_eddsa_verifier_parse_errors"))
	})
}
