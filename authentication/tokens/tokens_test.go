package tokens_test

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/authentication/tokens/jwt"
	"github.com/primandproper/primitives-go/v3/authentication/tokens/paseto"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// subjectOf is a service that only checks tokens. It has no IssueToken to call.
func subjectOf(t *testing.T, verifier tokens.Verifier, token string) string {
	t.Helper()

	claims, err := verifier.ParseToken(t.Context(), token)
	must.NoError(t, err)

	return claims.Subject()
}

func TestVerifier(T *testing.T) {
	T.Parallel()

	keys := tokens.Keyset{"k1": make([]byte, 32)}

	T.Run("jwt", func(t *testing.T) {
		t.Parallel()

		issuer, err := jwt.NewIssuer("issuer", "audience", "k1", keys)
		must.NoError(t, err)

		token, _, err := issuer.IssueToken(t.Context(), "subject", time.Minute, nil)
		must.NoError(t, err)
		test.EqOp(t, "subject", subjectOf(t, issuer, token))
	})

	T.Run("paseto", func(t *testing.T) {
		t.Parallel()

		issuer, err := paseto.NewIssuer("issuer", "audience", "k1", keys)
		must.NoError(t, err)

		token, _, err := issuer.IssueToken(t.Context(), "subject", time.Minute, nil)
		must.NoError(t, err)
		test.EqOp(t, "subject", subjectOf(t, issuer, token))
	})

	T.Run("the interface cannot mint", func(t *testing.T) {
		t.Parallel()

		type verifierOnly struct{ tokens.Verifier }

		_, canIssue := any(verifierOnly{}).(tokens.Issuer)
		test.False(t, canIssue)
	})
}
