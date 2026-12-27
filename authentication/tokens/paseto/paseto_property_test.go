package paseto

import (
	"bytes"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// Two issuers share an implicit assertion only when they agree on both the
// issuer and the audience. The alphabet is the encoding's own, so that a value
// posing as a length prefix is drawn often.
func TestProperty_ImplicitAssertion_Injective(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		part := rapid.StringMatching(`[0-3:a]{0,6}`)
		issuerA, audienceA := part.Draw(t, "issuerA"), part.Draw(t, "audienceA")
		issuerB, audienceB := part.Draw(t, "issuerB"), part.Draw(t, "audienceB")

		same := issuerA == issuerB && audienceA == audienceB
		equal := bytes.Equal(implicitAssertion(issuerA, audienceA), implicitAssertion(issuerB, audienceB))

		test.EqOp(t, same, equal)
	})
}

// claimValues generates what a claim holds once a token has been parsed: a JSON
// value, decoded into an any.
//
// It leaves out every number that is not a float64, because a parsed claim's
// numbers are all float64s: an int64 past 2^53 does not come back as itself.
// It leaves out strings that are not valid UTF-8 because JSON cannot carry them.
func claimValues() *rapid.Generator[any] {
	scalar := rapid.OneOf(
		rapid.Just[any](nil),
		rapid.String().AsAny(),
		rapid.Bool().AsAny(),
		rapid.Float64().AsAny(),
	)

	return rapid.OneOf(
		scalar,
		rapid.SliceOfN(scalar, 0, 3).AsAny(),
		rapid.MapOfN(rapid.String(), scalar, 0, 3).AsAny(),
	)
}

// extraClaims generates application claims under any name but the reserved
// ones, which IssueToken refuses.
func extraClaims() *rapid.Generator[map[string]any] {
	name := rapid.String().Filter(func(s string) bool {
		_, reserved := tokens.ReservedClaimKeys[s]

		return !reserved
	})

	return rapid.MapOfN(name, claimValues(), 0, 4)
}

// propertyIssuers are both forms this package mints. Each holds a second key, so
// that a token altered to name another key can name one that is held.
func propertyIssuers(t *testing.T) map[string]tokens.IssuerVerifier {
	t.Helper()

	return map[string]tokens.IssuerVerifier{
		"Issuer":       newRotationIssuer(t, "k1", tokens.Keyset{"k1": rotationKey1, "k2": rotationKey2}),
		"PublicIssuer": newPublicIssuer(t, "k1", privateKeyset{"k1": edKey1, "k2": edKey2}),
	}
}

func TestProperty_Issuers_RoundTrip(T *testing.T) {
	T.Parallel()

	for name, issuer := range propertyIssuers(T) {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			rapid.Check(t, func(rt *rapid.T) {
				subject := rapid.String().Draw(rt, "subject")
				extra := extraClaims().Draw(rt, "extraClaims")

				token, jti, err := issuer.IssueToken(t.Context(), subject, exampleExpiry, extra)
				must.NoError(rt, err)

				claims, err := issuer.ParseToken(t.Context(), token)
				must.NoError(rt, err)

				test.EqOp(rt, subject, claims.Subject())
				test.EqOp(rt, jti, claims.JTI())

				for key, want := range extra {
					got, ok := claims.Get(key)
					test.True(rt, ok, test.Sprintf("claim %q is missing", key))
					test.Eq(rt, want, got, test.Sprintf("claim %q", key))
				}
			})
		})
	}
}

// replaceCharacter draws a character other than c. It draws a distance from c
// rather than the character itself, because every minted token is different and a
// failure would otherwise not reproduce.
func replaceCharacter(t *rapid.T, c byte) byte {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

	if i := strings.IndexByte(alphabet, c); i >= 0 && rapid.Bool().Draw(t, "staysBase64") {
		return alphabet[(i+rapid.IntRange(1, len(alphabet)-1).Draw(t, "distance"))%len(alphabet)]
	}

	return c + rapid.ByteRange(1, 255).Draw(t, "byteDistance")
}

func TestProperty_Issuers_AlteredTokenFails(T *testing.T) {
	T.Parallel()

	for name, issuer := range propertyIssuers(T) {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			rapid.Check(t, func(rt *rapid.T) {
				subject := rapid.String().Draw(rt, "subject")

				token, _, err := issuer.IssueToken(t.Context(), subject, exampleExpiry, nil)
				must.NoError(rt, err)

				// Counted from the end, and drawn often near it: the final character
				// of a base64 segment can have bits that decode to nothing.
				at := len(token) - rapid.OneOf(
					rapid.IntRange(1, 4),
					rapid.IntRange(1, len(token)),
				).Draw(rt, "fromEnd")

				altered := []byte(token)
				altered[at] = replaceCharacter(rt, token[at])

				claims, err := issuer.ParseToken(t.Context(), string(altered))
				test.Error(rt, err)
				test.Nil(rt, claims)
			})
		})
	}
}
