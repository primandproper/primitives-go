package xchacha

import (
	"bytes"
	"testing"

	"github.com/primandproper/primitives-go/v3/testutils/gen"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// TestProperty_Cipher_RoundTrip checks Open(Seal(p, ad), ad) == p for any key,
// plaintext and associated data.
func TestProperty_Cipher_RoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		plaintext := rapid.SliceOfN(rapid.Byte(), 0, 1024).Draw(t, "plaintext")
		associatedData := rapid.SliceOfN(rapid.Byte(), 0, 1024).Draw(t, "associatedData")

		c, err := NewCipher(gen.MasterKey().Draw(t, "key"))
		must.NoError(t, err)

		sealed, err := c.Seal(t.Context(), plaintext, associatedData)
		must.NoError(t, err)

		opened, err := c.Open(t.Context(), sealed, associatedData)
		must.NoError(t, err)
		test.True(t, bytes.Equal(plaintext, opened), test.Sprintf("plaintext %x opened as %x", plaintext, opened))
	})
}
