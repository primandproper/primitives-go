package jwt

import (
	"crypto/ed25519"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/golang-jwt/jwt/v5"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// newRecordingIssuer builds an issuer with a RecordingObserver swapped in, so a
// test can both drive the issuer and assert what it observed.
func newRecordingIssuer(t *testing.T) (*Issuer, *observability.RecordingObserver) {
	t.Helper()

	s, err := NewIssuer("platform-test", t.Name(), exampleKeyID, tokens.Keyset{exampleKeyID: []byte(exampleSigningKey)})
	must.NoError(t, err)

	obs := observability.NewRecordingObserver()
	s.o11y = obs

	return s, obs
}

const (
	exampleKeyID      = "k1"
	exampleSigningKey = "HEREISA32CHARSECRETWHICHISMADEUP"
	ed25519SigningKey = "HEREISA64CHARSECRETWHICHISMADEUPHEREISA64CHARSECRETWHICHISMADEUP"
	exampleExpiry     = time.Minute * 10
	exampleSubject    = "user_id"
)

// craftJWT signs a JWT with the example key, bypassing IssueToken's claim
// ownership so a test can forge expired / wrong-audience tokens that still
// carry a valid signature.
func craftJWT(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	token.Header["kid"] = exampleKeyID

	tokenString, err := token.SignedString([]byte(exampleSigningKey))
	must.NoError(t, err)

	return tokenString
}

// validJWTClaims returns a fully-valid claim set for s that individual tests
// mutate one field at a time to isolate each validation rule.
func validJWTClaims(s *Issuer) jwt.MapClaims {
	now := time.Now().UTC()
	return jwt.MapClaims{
		"aud": s.audience,
		"iss": s.issuer,
		"sub": exampleSubject,
		"jti": "jti_123",
		"iat": jwt.NewNumericDate(now),
		"nbf": jwt.NewNumericDate(now.Add(-time.Minute)),
		"exp": jwt.NewNumericDate(now.Add(exampleExpiry)),
	}
}

func TestIssuer_IssueJWT(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		s, err := NewIssuer("platform-test", t.Name(), exampleKeyID, tokens.Keyset{exampleKeyID: []byte(exampleSigningKey)})
		must.NoError(t, err)

		ctx := t.Context()

		actual, _, err := s.IssueToken(ctx, exampleSubject, exampleExpiry, nil)
		test.NoError(t, err)

		claims, err := s.ParseToken(ctx, actual)
		test.NoError(t, err)
		test.EqOp(t, exampleSubject, claims.Subject())
	})

	T.Run("with extra claims", func(t *testing.T) {
		t.Parallel()

		s, err := NewIssuer("platform-test", t.Name(), exampleKeyID, tokens.Keyset{exampleKeyID: []byte(exampleSigningKey)})
		must.NoError(t, err)

		ctx := t.Context()

		accountID := "account_123"
		sessionID := "session_456"

		tokenStr, jti, err := s.IssueToken(ctx, exampleSubject, exampleExpiry, map[string]any{
			"account_id": accountID,
			"sid":        sessionID,
		})
		test.NoError(t, err)
		test.NotEq(t, "", tokenStr)
		test.NotEq(t, "", jti)

		claims, err := s.ParseToken(ctx, tokenStr)
		must.NoError(t, err)

		test.EqOp(t, exampleSubject, claims.Subject())
		test.EqOp(t, jti, claims.JTI())
		test.False(t, claims.ExpiresAt().IsZero())

		gotAccount, ok := claims.GetString("account_id")
		test.True(t, ok)
		test.EqOp(t, accountID, gotAccount)

		gotSession, ok := claims.GetString("sid")
		test.True(t, ok)
		test.EqOp(t, sessionID, gotSession)

		raw, ok := claims.Get("account_id")
		test.True(t, ok)
		test.Eq(t, any(accountID), raw)
	})

	T.Run("rejects reserved claim key", func(t *testing.T) {
		t.Parallel()

		s, err := NewIssuer("platform-test", t.Name(), exampleKeyID, tokens.Keyset{exampleKeyID: []byte(exampleSigningKey)})
		must.NoError(t, err)

		_, _, err = s.IssueToken(t.Context(), exampleSubject, exampleExpiry, map[string]any{
			"sub": "attacker_id",
		})
		test.ErrorIs(t, err, tokens.ErrReservedClaim)
	})
}

func TestIssuer_ParseToken(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		s, err := NewIssuer("platform-test", t.Name(), exampleKeyID, tokens.Keyset{exampleKeyID: []byte(exampleSigningKey)})
		must.NoError(t, err)

		ctx := t.Context()

		issuedToken, _, err := s.IssueToken(ctx, exampleSubject, exampleExpiry, nil)
		test.NoError(t, err)

		claims, err := s.ParseToken(ctx, issuedToken)
		test.NoError(t, err)
		test.EqOp(t, exampleSubject, claims.Subject())
	})

	T.Run("with invalid algo", func(t *testing.T) {
		t.Parallel()

		token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{})

		cryptoSigner := ed25519.PrivateKey(ed25519SigningKey)
		tokenString, err := token.SignedString(cryptoSigner)
		must.NoError(t, err)

		ctx := t.Context()

		s, obs := newRecordingIssuer(t)

		claims, err := s.ParseToken(ctx, tokenString)
		test.Error(t, err)
		test.Nil(t, claims)

		op := obs.ObservedOperationWithKeys(t)
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("with a token that is not a JWT", func(t *testing.T) {
		t.Parallel()

		s, obs := newRecordingIssuer(t)

		claims, err := s.ParseToken(t.Context(), "nonsense")
		test.ErrorIs(t, err, jwt.ErrTokenMalformed)
		test.Nil(t, claims)

		op := obs.ObservedOperationWithKeys(t)
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("missing optional claim returns empty string", func(t *testing.T) {
		t.Parallel()

		s, err := NewIssuer("platform-test", t.Name(), exampleKeyID, tokens.Keyset{exampleKeyID: []byte(exampleSigningKey)})
		must.NoError(t, err)

		ctx := t.Context()

		tokenStr, _, err := s.IssueToken(ctx, exampleSubject, exampleExpiry, nil)
		must.NoError(t, err)

		claims, err := s.ParseToken(ctx, tokenStr)
		must.NoError(t, err)

		gotSession, ok := claims.GetString("sid")
		test.False(t, ok)
		test.EqOp(t, "", gotSession)

		raw, ok := claims.Get("sid")
		test.False(t, ok)
		test.Nil(t, raw)
	})

	T.Run("rejects expired token", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t)

		claims := validJWTClaims(s)
		claims["exp"] = jwt.NewNumericDate(time.Now().Add(-time.Hour))

		parsed, err := s.ParseToken(t.Context(), craftJWT(t, claims))
		test.ErrorIs(t, err, jwt.ErrTokenExpired)
		test.Nil(t, parsed)
	})

	T.Run("rejects token missing exp claim", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t)

		claims := validJWTClaims(s)
		delete(claims, "exp")

		parsed, err := s.ParseToken(t.Context(), craftJWT(t, claims))
		test.ErrorIs(t, err, jwt.ErrTokenRequiredClaimMissing)
		test.Nil(t, parsed)
	})

	T.Run("rejects mismatched audience", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t)

		claims := validJWTClaims(s)
		claims["aud"] = "some-other-service"

		parsed, err := s.ParseToken(t.Context(), craftJWT(t, claims))
		test.ErrorIs(t, err, jwt.ErrTokenInvalidAudience)
		test.Nil(t, parsed)
	})

	T.Run("rejects mismatched issuer", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t)

		claims := validJWTClaims(s)
		claims["iss"] = "some-other-issuer"

		parsed, err := s.ParseToken(t.Context(), craftJWT(t, claims))
		test.ErrorIs(t, err, jwt.ErrTokenInvalidIssuer)
		test.Nil(t, parsed)
	})
}

func TestNewIssuer_rejectsAnEmptyKey(T *testing.T) {
	T.Parallel()

	// HS256 will mint and verify tokens under a zero-length HMAC key, so anyone
	// who knows the algorithm can forge one.
	for _, key := range [][]byte{nil, {}} {
		T.Run("rejects an empty signing key", func(t *testing.T) {
			t.Parallel()

			issuer, err := NewIssuer("platform-test", t.Name(), exampleKeyID, tokens.Keyset{exampleKeyID: key})
			test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
			test.Nil(t, issuer)
		})
	}
}

func TestIssuer_ParseToken_mapsProviderSentinels(T *testing.T) {
	T.Parallel()

	// The Verifier interface promises provider-independent errors, so a refresh
	// flow branching on tokens.ErrTokenExpired keeps working across a
	// JWT-to-PASETO switch the design calls safe.
	T.Run("an expired token reports tokens.ErrTokenExpired", func(t *testing.T) {
		t.Parallel()

		key := []byte("00000000000000000000000000000000")

		issuer, err := NewIssuer("platform-test", t.Name(), exampleKeyID, tokens.Keyset{exampleKeyID: key})
		must.NoError(t, err)

		// Built directly rather than through IssueToken, which clamps a
		// non-positive expiry up to its default.
		now := time.Now()
		unsigned := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"iss": "platform-test",
			"aud": t.Name(),
			"sub": "subject",
			"iat": now.Add(-2 * time.Hour).Unix(),
			"exp": now.Add(-time.Hour).Unix(),
		})
		unsigned.Header["kid"] = exampleKeyID

		token, err := unsigned.SignedString(key)
		must.NoError(t, err)

		claims, err := issuer.ParseToken(t.Context(), token)
		test.Nil(t, claims)
		test.ErrorIs(t, err, tokens.ErrTokenExpired)
	})
}

// A signature's length leaves unused bits in its last base64url character: two
// under HS256, four under EdDSA. A minted token has them zero, so the character
// after the minted one decodes to the same signature.
func TestIssuers_ParseToken_rejectsUnusedSignatureBits(T *testing.T) {
	T.Parallel()

	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

	for name, issuer := range map[string]tokens.IssuerVerifier{
		"Issuer":      newRotationIssuer(T, "k1", tokens.Keyset{"k1": rotationKey1}),
		"EdDSAIssuer": newEdDSAIssuer(T, "k1", privateKeyset{"k1": edKey1}),
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			token := mustIssue(t, issuer)
			last := len(token) - 1

			claims, err := issuer.ParseToken(t.Context(), token[:last]+string(alphabet[strings.IndexByte(alphabet, token[last])+1]))
			test.ErrorIs(t, err, jwt.ErrTokenMalformed)
			test.Nil(t, claims)
		})
	}
}

// base64 decoding skips CR and LF, so a line break added to a minted token's
// signature leaves the signature it decodes to unchanged.
func TestIssuers_ParseToken_rejectsLineBreaks(T *testing.T) {
	T.Parallel()

	for name, issuer := range map[string]tokens.IssuerVerifier{
		"Issuer":      newRotationIssuer(T, "k1", tokens.Keyset{"k1": rotationKey1}),
		"EdDSAIssuer": newEdDSAIssuer(T, "k1", privateKeyset{"k1": edKey1}),
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			token := mustIssue(t, issuer)
			inSignature := len(token) - 10

			for _, altered := range []string{
				token + "\n",
				token + "\r",
				token + "\r\n",
				"\n" + token,
				token[:inSignature] + "\n" + token[inSignature:],
				token[:inSignature] + "\r" + token[inSignature:],
			} {
				claims, err := issuer.ParseToken(t.Context(), altered)
				test.ErrorIs(t, err, jwt.ErrTokenMalformed, test.Sprintf("token %q", altered))
				test.Nil(t, claims)
			}
		})
	}
}
