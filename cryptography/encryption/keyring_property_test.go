package encryption_test

import (
	"bytes"
	"testing"

	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	"github.com/primandproper/primitives-go/v3/testutils/gen"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// maxPropertyPlaintext bounds generated plaintexts and associated data. Nothing
// in the frame or the cipher changes shape with length past a few blocks, so a
// larger bound would buy slower checks rather than different ones.
const maxPropertyPlaintext = 1024

func bytesUpTo(n int) *rapid.Generator[[]byte] {
	return rapid.SliceOfN(rapid.Byte(), 0, n)
}

// TestProperty_Keyring_RoundTrip checks Decrypt(Encrypt(p, ad), ad) == p for any
// plaintext, associated data and ring — and that the ciphertext still opens
// after a rotation, under a ring holding the same keys with any of them
// current, since that is the whole promise of a ciphertext naming its key.
func TestProperty_Keyring_RoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		spec := gen.Ring().Draw(t, "ring")
		plaintext := bytesUpTo(maxPropertyPlaintext).Draw(t, "plaintext")
		associatedData := bytesUpTo(maxPropertyPlaintext).Draw(t, "associatedData")

		ring, err := spec.Build(spec.Current)
		must.NoError(t, err)

		ciphertext, err := ring.Encrypt(t.Context(), plaintext, associatedData)
		must.NoError(t, err)

		opened, err := ring.Decrypt(t.Context(), ciphertext, associatedData)
		must.NoError(t, err)
		test.True(t, bytes.Equal(plaintext, opened), test.Sprintf("plaintext %x opened as %x", plaintext, opened))

		rotatedTo := rapid.SampledFrom(spec.IDs()).Draw(t, "rotatedTo")

		rotated, err := spec.Build(rotatedTo)
		must.NoError(t, err)

		opened, err = rotated.Decrypt(t.Context(), ciphertext, associatedData)
		must.NoError(t, err)
		test.True(t, bytes.Equal(plaintext, opened), test.Sprintf("after rotating to %q, plaintext %x opened as %x", rotatedTo, plaintext, opened))
	})
}

// TestProperty_Keyring_TamperedCiphertextFails checks that changing any single
// byte of a ciphertext, to any other value, makes it fail to open — the frame
// header included, since the header is authenticated and a rewritten key ID is
// the attack that authentication exists to stop.
func TestProperty_Keyring_TamperedCiphertextFails(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		spec := gen.Ring().Draw(t, "ring")
		plaintext := bytesUpTo(maxPropertyPlaintext).Draw(t, "plaintext")
		associatedData := bytesUpTo(maxPropertyPlaintext).Draw(t, "associatedData")

		ring, err := spec.Build(spec.Current)
		must.NoError(t, err)

		ciphertext, err := ring.Encrypt(t.Context(), plaintext, associatedData)
		must.NoError(t, err)

		at := rapid.IntRange(0, len(ciphertext)-1).Draw(t, "at")
		// XOR with a non-zero mask is a change to some other byte value, and
		// every other value is reachable.
		mask := rapid.ByteMin(1).Draw(t, "mask")

		tampered := bytes.Clone(ciphertext)
		tampered[at] ^= mask

		opened, err := ring.Decrypt(t.Context(), tampered, associatedData)
		test.Error(t, err)
		test.Nil(t, opened)
	})
}

// TestProperty_Keyring_ChangedAssociatedDataFails checks that a ciphertext
// opened with associated data differing from what it was sealed with — by one
// byte changed, added or removed — fails to open. That is what stops a
// ciphertext lifted from one row being accepted in another.
func TestProperty_Keyring_ChangedAssociatedDataFails(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		spec := gen.Ring().Draw(t, "ring")
		plaintext := bytesUpTo(maxPropertyPlaintext).Draw(t, "plaintext")
		associatedData := bytesUpTo(maxPropertyPlaintext).Draw(t, "associatedData")

		ring, err := spec.Build(spec.Current)
		must.NoError(t, err)

		ciphertext, err := ring.Encrypt(t.Context(), plaintext, associatedData)
		must.NoError(t, err)

		changed := changeOneByte(t, associatedData)

		opened, err := ring.Decrypt(t.Context(), ciphertext, changed)
		test.ErrorIs(t, err, encryption.ErrAuthenticationFailed)
		test.Nil(t, opened)
	})
}

// changeOneByte returns b with exactly one byte changed, inserted or removed.
func changeOneByte(t *rapid.T, b []byte) []byte {
	kinds := []string{"insert"}
	if len(b) > 0 {
		kinds = append(kinds, "flip", "remove")
	}

	switch rapid.SampledFrom(kinds).Draw(t, "change") {
	case "flip":
		out := bytes.Clone(b)
		out[rapid.IntRange(0, len(b)-1).Draw(t, "at")] ^= rapid.ByteMin(1).Draw(t, "mask")

		return out
	case "remove":
		at := rapid.IntRange(0, len(b)-1).Draw(t, "at")

		return append(bytes.Clone(b[:at]), b[at+1:]...)
	default:
		at := rapid.IntRange(0, len(b)).Draw(t, "at")
		inserted := rapid.Byte().Draw(t, "byte")

		out := append(bytes.Clone(b[:at]), inserted)

		return append(out, b[at:]...)
	}
}

// TestProperty_Keyring_ArbitraryCiphertextNeverPanics hands Decrypt arbitrary
// bytes, which is what a corrupted column or a hostile caller supplies. The
// frame parser sits in front of everything else, so this is its property seen
// from outside: whatever arrives, the answer is an error, never a panic and
// never a plaintext.
func TestProperty_Keyring_ArbitraryCiphertextNeverPanics(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		spec := gen.Ring().Draw(t, "ring")

		ring, err := spec.Build(spec.Current)
		must.NoError(t, err)

		garbage := bytesUpTo(2*encryption.MaxKeyIDLength).Draw(t, "ciphertext")

		// Often frame it as a real ciphertext would be, naming a key the ring
		// holds, so the input gets past the header and reaches the cipher
		// rather than being turned away at byte zero every time.
		if rapid.Bool().Draw(t, "framed") {
			id := rapid.SampledFrom(spec.IDs()).Draw(t, "id")
			// The leading 1 is the frame version this build writes.
			garbage = append(append([]byte{1, byte(len(id))}, id...), garbage...)
		}

		opened, err := ring.Decrypt(t.Context(), garbage, nil)
		test.Error(t, err)
		test.Nil(t, opened)
	})
}
