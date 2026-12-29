package gen

import (
	"testing"
	"time"
	"unicode/utf8"

	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	"github.com/primandproper/primitives-go/v3/cryptography/encryption/aes"
	"github.com/primandproper/primitives-go/v3/tenancy"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// These check the generators' own contracts — that what they promise to
// produce is what they produce — so a property test failing on a generated
// value is failing on the code under test and not on a generator that wandered
// outside its documentation.

func TestProperty_OwnerID_NonEmptyUTF8(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		owner := OwnerID().Draw(t, "owner")

		test.NotEq(t, "", owner)
		test.True(t, utf8.ValidString(owner))
	})
}

func TestProperty_Scope_Coverage(T *testing.T) {
	T.Parallel()

	T.Run("covers all three states", func(t *testing.T) {
		t.Parallel()

		var unset, global, owned bool

		rapid.Check(t, func(rt *rapid.T) {
			s := Scope().Draw(rt, "scope")

			switch {
			case s.Validate() != nil:
				unset = true
			case s.IsGlobal():
				global = true
			default:
				owned = true

				test.EqOp(rt, tenancy.Of(s.Owner()), s)
			}
		})

		test.True(t, unset)
		test.True(t, global)
		test.True(t, owned)
	})

	T.Run("known scopes all validate", func(t *testing.T) {
		t.Parallel()

		rapid.Check(t, func(rt *rapid.T) {
			test.NoError(rt, KnownScope().Draw(rt, "scope").Validate())
		})
	})
}

func TestProperty_QueryFilter_Valid(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		qf := QueryFilter().Draw(t, "filter")
		must.NotNil(t, qf)

		// The one input error the generator promises not to produce.
		test.NoError(t, qf.Normalize())

		for _, at := range []*time.Time{qf.CreatedAfter, qf.CreatedBefore, qf.UpdatedAfter, qf.UpdatedBefore} {
			if at != nil {
				test.EqOp(t, time.UTC, at.Location())
			}
		}
	})
}

func TestProperty_KeyID_FitsTheFrame(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		id := KeyID().Draw(t, "id")

		test.Between(t, 1, len(id), encryption.MaxKeyIDLength)
	})
}

func TestProperty_Ring_Builds(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		spec := Ring().Draw(t, "ring")

		test.Between(t, 1, len(spec.Keys), maxGeneratedRingSize)
		test.MapContainsKey(t, spec.Keys, spec.Current)

		for _, material := range spec.Keys {
			test.Len(t, aes.KeyLength, []byte(material))
		}

		ring, err := spec.Build(spec.Current)
		must.NoError(t, err)
		test.EqOp(t, spec.Current, ring.CurrentKeyID())
		test.SliceContainsAll(t, spec.IDs(), ring.KeyIDs())
	})
}

func TestProperty_Duration_Coverage(t *testing.T) {
	t.Parallel()

	var zero, negative, positive bool

	rapid.Check(t, func(rt *rapid.T) {
		switch d := Duration().Draw(rt, "duration"); {
		case d == 0:
			zero = true
		case d < 0:
			negative = true
		default:
			positive = true
		}
	})

	test.True(t, zero)
	test.True(t, negative)
	test.True(t, positive)
}
