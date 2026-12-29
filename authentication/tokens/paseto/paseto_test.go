package paseto

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"

	"aidanwoods.dev/go-paseto"
	"github.com/golang-jwt/jwt/v5"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// craftToken encrypts an arbitrary claim set with the issuer's key, bypassing
// IssueToken's claim ownership so a test can forge expired / wrong-audience
// tokens that still authenticate.
func craftToken(t *testing.T, s *Issuer, claims map[string]any) string {
	t.Helper()

	token, err := paseto.MakeToken(claims, []byte(exampleKeyID))
	must.NoError(t, err)

	return token.V4Encrypt(s.ring.Current().Material, s.implicit)
}

// validClaims returns a fully-valid claim set for s that individual tests
// mutate one field at a time to isolate each validation rule.
func validClaims(s *Issuer) map[string]any {
	now := time.Now().UTC()
	return map[string]any{
		"aud": s.audience,
		"iss": s.issuer,
		"sub": exampleSubject,
		"jti": "jti_123",
		"iat": now,
		"nbf": now.Add(-time.Minute),
		"exp": now.Add(exampleExpiry),
	}
}

const (
	exampleKeyID      = "k1"
	exampleSigningKey = "HEREISA32CHARSECRETWHICHISMADEUP"
	ed25519SigningKey = "HEREISA64CHARSECRETWHICHISMADEUPHEREISA64CHARSECRETWHICHISMADEUP"
	exampleExpiry     = time.Minute * 10

	// exampleV2Token is a genuine v2.local token, minted by the library this
	// package used before v4.local. It is sealed under exampleSigningKey, issued
	// by "platform-test" for exampleV2Audience, and expires in the year 9999, so
	// the protocol version is the only thing wrong with it.
	exampleV2Token    = "v2.local.KLqgFSKwxEqth1koPcJfwN3BXWYXx5KRP-wFrYcN-XpCW_6tRfaYhNZ0DFb6xWYSEM8P09fary_3iLgEXelAbzs0AJWoh-RX-NHAVfjbNvH6i6z533LSbE39YR_fe1Akxy6eQ3jjxq7OTp_TxdCxIImovRf3q_mOYtrTciK6zDtrj-_YKjgo9Wny47oO24bxiy2UhudKcs3CR2w4uFrxXYEmuPUkxOaNDJM59ZpiMSWjLM8e3ri_-faIRrujDKVbuky8tRxyj-_RwA.Zm9vdGVy"
	exampleV2Audience = "v2-audience"
	exampleSubject    = "user_id"
)

// newRecordingIssuer builds an issuer with a RecordingObserver swapped in, so a
// test can drive its methods and assert what it observed.
func newRecordingIssuer(t *testing.T, signingKey []byte) (*Issuer, *observability.RecordingObserver) {
	t.Helper()

	s, err := NewIssuer("platform-test", t.Name(), exampleKeyID, tokens.Keyset{exampleKeyID: signingKey})
	must.NoError(t, err)

	obs := observability.NewRecordingObserver()
	s.o11y = obs

	return s, obs
}

func TestIssuer_IssueToken(T *testing.T) {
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

	T.Run("mints v4.local with the key ID as its footer, and every claim survives", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t, []byte(exampleSigningKey))

		before := time.Now()
		tokenStr, jti, err := s.IssueToken(t.Context(), exampleSubject, exampleExpiry, map[string]any{
			"account_id": "account_123",
			"admin":      true,
			"level":      3,
			"scopes":     []string{"read", "write"},
		})
		must.NoError(t, err)
		after := time.Now()

		test.StrHasPrefix(t, "v4.local.", tokenStr)
		test.EqOp(t, exampleKeyID, footerOf(t, tokenStr))

		claims, err := s.ParseToken(t.Context(), tokenStr)
		must.NoError(t, err)

		for key, want := range map[string]any{
			"iss":        "platform-test",
			"aud":        t.Name(),
			"sub":        exampleSubject,
			"jti":        jti,
			"account_id": "account_123",
			"admin":      true,
			"level":      float64(3),
			"scopes":     []any{"read", "write"},
		} {
			got, ok := claims.Get(key)
			test.True(t, ok, test.Sprintf("claim %q", key))
			test.Eq(t, want, got, test.Sprintf("claim %q", key))
		}

		parsed, ok := claims.(pasetoClaims)
		must.True(t, ok)

		for key, offset := range map[string]time.Duration{
			"iat": 0,
			"nbf": -time.Minute,
			"exp": exampleExpiry,
		} {
			got, timeOK := claimTime(parsed, key)
			must.True(t, timeOK, must.Sprintf("claim %q", key))
			test.False(t, got.Before(before.Add(offset)), test.Sprintf("claim %q is %s", key, got))
			test.False(t, got.After(after.Add(offset)), test.Sprintf("claim %q is %s", key, got))
		}
	})

	T.Run("a non-positive expiry becomes ten minutes", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t, []byte(exampleSigningKey))

		before := time.Now()
		tokenStr, _, err := s.IssueToken(t.Context(), exampleSubject, 0, nil)
		must.NoError(t, err)

		claims, err := s.ParseToken(t.Context(), tokenStr)
		must.NoError(t, err)
		test.False(t, claims.ExpiresAt().Before(before.Add(10*time.Minute)))
	})

	T.Run("reports a claim that cannot be encoded", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t, []byte(exampleSigningKey))

		tokenStr, jti, err := s.IssueToken(t.Context(), exampleSubject, exampleExpiry, map[string]any{
			"bad": make(chan int),
		})
		test.Error(t, err)
		test.EqOp(t, "", tokenStr)
		test.EqOp(t, "", jti)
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

		s, obs := newRecordingIssuer(t, []byte(exampleSigningKey))

		claims, err := s.ParseToken(ctx, tokenString)
		test.Error(t, err)
		test.Nil(t, claims)

		// The decryption failure must have been recorded on the operation.
		op := obs.ObservedOperationWithKeys(t)
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("with the wrong key under the same ID", func(t *testing.T) {
		t.Parallel()

		minter, _ := newRecordingIssuer(t, []byte(exampleSigningKey))
		s, obs := newRecordingIssuer(t, []byte("00000000000000000000000000000000"))

		tokenStr, _, err := minter.IssueToken(t.Context(), exampleSubject, exampleExpiry, nil)
		must.NoError(t, err)

		claims, err := s.ParseToken(t.Context(), tokenStr)
		must.ErrorContains(t, err, "parsing PASETO token")
		test.Nil(t, claims)

		op := obs.ObservedOperationWithKeys(t)
		must.SliceLen(t, 1, op.Errors)
	})

	// The implicit assertion binds a token to its issuer and audience, so these
	// fail authentication before a claim is read, not on the claim checks.
	for _, tc := range []struct{ name, issuer, audience string }{
		{"rejects a token minted for another audience", "issuer-a", "audience-b"},
		{"rejects a token minted by another issuer", "issuer-b", "audience-a"},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			minter, err := NewIssuer("issuer-a", "audience-a", exampleKeyID, tokens.Keyset{exampleKeyID: []byte(exampleSigningKey)})
			must.NoError(t, err)

			tokenStr, _, err := minter.IssueToken(t.Context(), exampleSubject, exampleExpiry, nil)
			must.NoError(t, err)

			parser, err := NewIssuer(tc.issuer, tc.audience, exampleKeyID, tokens.Keyset{exampleKeyID: []byte(exampleSigningKey)})
			must.NoError(t, err)

			claims, err := parser.ParseToken(t.Context(), tokenStr)
			must.Error(t, err)
			test.Nil(t, claims)
			test.False(t, errors.Is(err, tokens.ErrInvalidAudience))
			test.False(t, errors.Is(err, tokens.ErrInvalidIssuer))
		})
	}

	T.Run("rejects a v2.local token", func(t *testing.T) {
		t.Parallel()

		s, err := NewIssuer("platform-test", exampleV2Audience, exampleKeyID, tokens.Keyset{exampleKeyID: []byte(exampleSigningKey)})
		must.NoError(t, err)

		claims, err := s.ParseToken(t.Context(), exampleV2Token)
		must.ErrorContains(t, err, "parsing PASETO token")
		test.Nil(t, claims)
	})

	// 1e999 is valid JSON and overflows a float64. The library's own accessor
	// panics on it.
	T.Run("reports a claim that does not decode", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t, []byte(exampleSigningKey))

		claims := validClaims(s)
		claims["huge"] = json.Number("1e999")

		parsed, err := s.ParseToken(t.Context(), craftToken(t, s, claims))
		test.Error(t, err)
		test.Nil(t, parsed)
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

	// Regression: decrypting into a map performs authenticated decryption only,
	// so an expired token would otherwise parse cleanly with no error.
	T.Run("rejects expired token", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t, []byte(exampleSigningKey))

		claims := validClaims(s)
		claims["exp"] = time.Now().Add(-time.Hour).UTC()

		parsed, err := s.ParseToken(t.Context(), craftToken(t, s, claims))
		test.ErrorIs(t, err, tokens.ErrTokenExpired)
		test.Nil(t, parsed)
	})

	T.Run("rejects token missing exp claim", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t, []byte(exampleSigningKey))

		claims := validClaims(s)
		delete(claims, "exp")

		parsed, err := s.ParseToken(t.Context(), craftToken(t, s, claims))
		test.ErrorIs(t, err, tokens.ErrTokenExpired)
		test.Nil(t, parsed)
	})

	T.Run("rejects not-yet-valid token", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t, []byte(exampleSigningKey))

		claims := validClaims(s)
		claims["nbf"] = time.Now().Add(time.Hour).UTC()

		parsed, err := s.ParseToken(t.Context(), craftToken(t, s, claims))
		test.ErrorIs(t, err, tokens.ErrTokenNotYetValid)
		test.Nil(t, parsed)
	})

	T.Run("rejects mismatched audience", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t, []byte(exampleSigningKey))

		claims := validClaims(s)
		claims["aud"] = "some-other-service"

		parsed, err := s.ParseToken(t.Context(), craftToken(t, s, claims))
		test.ErrorIs(t, err, tokens.ErrInvalidAudience)
		test.Nil(t, parsed)
	})

	T.Run("rejects mismatched issuer", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t, []byte(exampleSigningKey))

		claims := validClaims(s)
		claims["iss"] = "some-other-issuer"

		parsed, err := s.ParseToken(t.Context(), craftToken(t, s, claims))
		test.ErrorIs(t, err, tokens.ErrInvalidIssuer)
		test.Nil(t, parsed)
	})

	// A freshly crafted, fully-valid token must still pass, proving the
	// validation above does not reject legitimate tokens.
	T.Run("accepts a valid crafted token", func(t *testing.T) {
		t.Parallel()

		s, _ := newRecordingIssuer(t, []byte(exampleSigningKey))

		parsed, err := s.ParseToken(t.Context(), craftToken(t, s, validClaims(s)))
		test.NoError(t, err)
		must.NotNil(t, parsed)
		test.EqOp(t, exampleSubject, parsed.Subject())
	})
}

func TestNewIssuer_rejectsAnEmptyKey(T *testing.T) {
	T.Parallel()

	// A zero-length key is not a secret; tokens minted under one are forgeable
	// by anyone who notices.
	for _, key := range [][]byte{nil, {}} {
		T.Run("rejects an empty signing key", func(t *testing.T) {
			t.Parallel()

			issuer, err := NewIssuer("platform-test", t.Name(), exampleKeyID, tokens.Keyset{exampleKeyID: key})
			test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
			test.Nil(t, issuer)
		})
	}
}

func TestNewIssuer_rejectsAWrongLengthKey(T *testing.T) {
	T.Parallel()

	// A v4.local key is exactly 32 bytes. The library answers any other length
	// with a random key beside its error, so nothing may be built from one.
	for _, length := range []int{1, 16, 31, 33, 64} {
		T.Run("rejects a signing key of the wrong length", func(t *testing.T) {
			t.Parallel()

			issuer, err := NewIssuer("platform-test", t.Name(), exampleKeyID, tokens.Keyset{exampleKeyID: make([]byte, length)})
			test.ErrorIs(t, err, platformerrors.ErrUnrecognizedInputValue, test.Sprintf("length %d", length))
			test.Nil(t, issuer, test.Sprintf("length %d", length))
		})
	}
}

// The encoding is wire format: a change to it invalidates every outstanding
// token, so it is pinned literally.
func Test_implicitAssertion(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "6:issuer8:audience", string(implicitAssertion("issuer", "audience")))
	})

	T.Run("empty parts are still encoded", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "0:0:", string(implicitAssertion("", "")))
	})

	T.Run("the parts cannot run together", func(t *testing.T) {
		t.Parallel()

		test.NotEq(t, implicitAssertion("ab", "c"), implicitAssertion("a", "bc"))
	})
}

// Test_officialVectors checks the library's v4.local against the official
// vectors, from https://github.com/paseto-standard/test-vectors (v4.json).
func Test_officialVectors(T *testing.T) {
	T.Parallel()

	const vectorKey = "707172737475767778797a7b7c7d7e7f808182838485868788898a8b8c8d8e8f"

	for _, tc := range []struct {
		name, token, payload, footer, implicit string
	}{
		{
			name:    "4-E-1",
			token:   "v4.local.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQAr68PS4AXe7If_ZgesdkUMvSwscFlAl1pk5HC0e8kApeaqMfGo_7OpBnwJOAbY9V7WU6abu74MmcUE8YWAiaArVI8XJ5hOb_4v9RmDkneN0S92dx0OW4pgy7omxgf3S8c3LlQg",
			payload: `{"data":"this is a secret message","exp":"2022-01-01T00:00:00+00:00"}`,
		},
		{
			name:     "4-E-7",
			token:    "v4.local.32VIErrEkmY4JVILovbmfPXKW9wT1OdQepjMTC_MOtjA4kiqw7_tcaOM5GNEcnTxl60WkwMsYXw6FSNb_UdJPXjpzm0KW9ojM5f4O2mRvE2IcweP-PRdoHjd5-RHCiExR1IK6t40KCCWLA7GYL9KFHzKlwY9_RnIfRrMQpueydLEAZGGcA.eyJraWQiOiJ6VmhNaVBCUDlmUmYyc25FY1Q3Z0ZUaW9lQTlDT2NOeTlEZmdMMVc2MGhhTiJ9",
			payload:  `{"data":"this is a secret message","exp":"2022-01-01T00:00:00+00:00"}`,
			footer:   `{"kid":"zVhMiPBP9fRf2snEcT7gFTioeA9COcNy9DfgL1W60haN"}`,
			implicit: `{"test-vector":"4-E-7"}`,
		},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			key, err := paseto.V4SymmetricKeyFromHex(vectorKey)
			must.NoError(t, err)

			parser := paseto.NewParserWithoutExpiryCheck()

			token, err := parser.ParseV4Local(key, tc.token, []byte(tc.implicit))
			must.NoError(t, err)
			test.EqOp(t, tc.payload, string(token.ClaimsJSON()))
			test.EqOp(t, tc.footer, string(token.Footer()))

			_, err = parser.ParseV4Local(key, tc.token, []byte("some other assertion"))
			test.Error(t, err)
		})
	}

	// 4-F-4 is 4-E-1 with its last byte altered.
	T.Run("4-F-4", func(t *testing.T) {
		t.Parallel()

		key, err := paseto.V4SymmetricKeyFromHex(vectorKey)
		must.NoError(t, err)

		_, err = paseto.NewParserWithoutExpiryCheck().ParseV4Local(key, "v4.local.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQAr68PS4AXe7If_ZgesdkUMvSwscFlAl1pk5HC0e8kApeaqMfGo_7OpBnwJOAbY9V7WU6abu74MmcUE8YWAiaArVI8XJ5hOb_4v9RmDkneN0S92dx0OW4pgy7omxgf3S8c3LlQh", nil)
		test.Error(t, err)
	})
}
