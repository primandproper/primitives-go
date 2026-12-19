package gen

import (
	"maps"
	"slices"

	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	"github.com/primandproper/primitives-go/v3/cryptography/encryption/aes"

	"pgregory.net/rapid"
)

// maxGeneratedRingSize bounds how many keys a generated ring holds. A ring in
// the middle of a rotation holds two or three; four leaves room for one that is
// behind on retiring its old keys without making every check build a dozen
// ciphers.
const maxGeneratedRingSize = 4

// KeyID generates an encryption.KeyID of any length the frame accepts, one to
// encryption.MaxKeyIDLength bytes, made of arbitrary bytes rather than only
// printable ones: the frame carries an ID as a length and raw bytes, so nothing
// about it should depend on what those bytes are.
func KeyID() *rapid.Generator[encryption.KeyID] {
	return rapid.Map(
		rapid.SliceOfN(rapid.Byte(), 1, encryption.MaxKeyIDLength),
		func(b []byte) encryption.KeyID { return encryption.KeyID(b) },
	)
}

// MasterKey generates key material of the length the module's cipher accepts.
func MasterKey() *rapid.Generator[encryption.MasterKey] {
	return rapid.Map(
		rapid.SliceOfN(rapid.Byte(), aes.KeyLength, aes.KeyLength),
		func(b []byte) encryption.MasterKey { return encryption.MasterKey(b) },
	)
}

// Keyset generates an encryption.Keyset of one to four keys, with distinct IDs
// and independently drawn material.
func Keyset() *rapid.Generator[encryption.Keyset] {
	return rapid.Map(
		rapid.MapOfN(KeyID(), MasterKey(), 1, maxGeneratedRingSize),
		func(m map[encryption.KeyID]encryption.MasterKey) encryption.Keyset { return encryption.Keyset(m) },
	)
}

// RingSpec is a keyset together with the key in it that new ciphertexts are
// written under: everything a Keyring is built from, without having built one.
type RingSpec struct {
	Keys    encryption.Keyset
	Current encryption.KeyID
}

// Ring generates a RingSpec whose current key is one of its keys.
func Ring() *rapid.Generator[RingSpec] {
	return rapid.Custom(func(t *rapid.T) RingSpec {
		keys := Keyset().Draw(t, "keys")

		// Sorted so the draw depends only on the keyset, not on map order:
		// rapid replays a failing case from its recorded draws, and an index
		// into a randomly ordered slice would name a different key each time.
		ids := slices.Sorted(maps.Keys(keys))

		return RingSpec{
			Keys:    keys,
			Current: rapid.SampledFrom(ids).Draw(t, "current"),
		}
	})
}

// IDs returns the spec's key IDs in sorted order.
func (s RingSpec) IDs() []encryption.KeyID {
	return slices.Sorted(maps.Keys(s.Keys))
}

// Build constructs the encryption.Keyring the spec describes, with an
// AES-256-GCM cipher per key, encrypting under current. It is a separate
// argument rather than s.Current so a test can build the same keys under a
// different current key, which is what a rotation is.
func (s RingSpec) Build(current encryption.KeyID) (*encryption.Keyring, error) {
	ringKeys := make([]encryption.RingKey, 0, len(s.Keys))

	for _, id := range s.IDs() {
		cipher, err := aes.NewCipher(s.Keys[id])
		if err != nil {
			return nil, err
		}

		ringKeys = append(ringKeys, encryption.RingKey{ID: id, Cipher: cipher})
	}

	return encryption.NewKeyring(current, ringKeys)
}
