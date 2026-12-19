package tenancy_test

import (
	"encoding/json"
	"testing"

	"github.com/primandproper/primitives-go/v3/cache"
	"github.com/primandproper/primitives-go/v3/tenancy"
	"github.com/primandproper/primitives-go/v3/testutils/gen"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"gopkg.in/yaml.v3"
	"pgregory.net/rapid"
)

// scopeHolder is a Scope inside a struct, which is how one reaches a codec in
// practice: a cached session, a job payload, a config section. A codec that
// handles the bare value and not the field is the failure a consumer meets.
type scopeHolder struct {
	Scope tenancy.Scope `json:"scope" yaml:"scope"`
}

// scopeCodec is one way a Scope crosses a boundary and comes back.
type scopeCodec struct {
	roundTrip func(t *rapid.T, in scopeHolder) scopeHolder
	name      string
	// blockedBy is the issue whose fix this codec's round trip waits on, or
	// zero. The property is written and kept, so the fix turns it on by
	// deleting this field rather than by remembering to write the test.
	blockedBy int
}

var scopeCodecs = []scopeCodec{
	{
		name: "json",
		roundTrip: func(t *rapid.T, in scopeHolder) scopeHolder {
			encoded, err := json.Marshal(in)
			must.NoError(t, err)

			var out scopeHolder
			must.NoError(t, json.Unmarshal(encoded, &out))

			return out
		},
	},
	{
		name:      "yaml",
		blockedBy: 105,
		roundTrip: func(t *rapid.T, in scopeHolder) scopeHolder {
			encoded, err := yaml.Marshal(in)
			must.NoError(t, err)

			var out scopeHolder
			must.NoError(t, yaml.Unmarshal(encoded, &out))

			return out
		},
	},
	{
		// The cache's default codec, rather than a CBOR library called
		// directly: what matters is whether a Scope survives being cached,
		// and NewDefaultCodec is what moves if the default ever does.
		name:      "cbor (cache default codec)",
		blockedBy: 105,
		roundTrip: func(t *rapid.T, in scopeHolder) scopeHolder {
			codec := cache.NewDefaultCodec[scopeHolder]()

			encoded, err := codec.Encode(&in)
			must.NoError(t, err)

			out, err := codec.Decode(encoded)
			must.NoError(t, err)
			must.NotNil(t, out)

			return *out
		},
	},
}

// TestProperty_Scope_CodecRoundTrip checks decode(encode(s)) == s for every
// Scope, through every codec a Scope is expected to cross, including the unset
// scope — which has to come back unset, not Global, since the two share an
// owner string and differ only in whether a decision was made.
func TestProperty_Scope_CodecRoundTrip(T *testing.T) {
	T.Parallel()

	for _, codec := range scopeCodecs {
		T.Run(codec.name, func(t *testing.T) {
			t.Parallel()

			if codec.blockedBy != 0 {
				t.Skipf("blocked by #%d", codec.blockedBy)
			}

			rapid.Check(t, func(rt *rapid.T) {
				in := scopeHolder{Scope: gen.Scope().Draw(rt, "scope")}

				test.EqOp(rt, in, codec.roundTrip(rt, in))
			})
		})
	}
}

// TestProperty_Scope_SQLRoundTrip checks that a scope written through Value
// scans back as itself, whichever of the two shapes a driver hands Scan for a
// TEXT column, and that the unset scope is refused at Value rather than written
// as the empty string Global is stored as.
func TestProperty_Scope_SQLRoundTrip(T *testing.T) {
	T.Parallel()

	T.Run("a known scope scans back as itself", func(t *testing.T) {
		t.Parallel()

		rapid.Check(t, func(rt *rapid.T) {
			in := gen.KnownScope().Draw(rt, "scope")

			value, err := in.Value()
			must.NoError(rt, err)

			owner, ok := value.(string)
			must.True(rt, ok)

			var fromString, fromBytes tenancy.Scope
			must.NoError(rt, fromString.Scan(owner))
			must.NoError(rt, fromBytes.Scan([]byte(owner)))

			test.EqOp(rt, in, fromString)
			test.EqOp(rt, in, fromBytes)
		})
	})

	T.Run("only the unset scope is refused", func(t *testing.T) {
		t.Parallel()

		rapid.Check(t, func(rt *rapid.T) {
			in := gen.Scope().Draw(rt, "scope")

			_, err := in.Value()
			if in == (tenancy.Scope{}) {
				test.ErrorIs(rt, err, tenancy.ErrNoScope)
			} else {
				test.NoError(rt, err)
			}
		})
	})
}
