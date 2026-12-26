package paseto

import (
	"bytes"
	"testing"

	"github.com/shoenig/test"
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
