package tenancy

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"errors"
	"testing"

	"github.com/primandproper/primitives-go/v3/cache"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"gopkg.in/yaml.v3"
)

func TestOf(t *testing.T) {
	t.Parallel()

	t.Run("names the owner", func(t *testing.T) {
		t.Parallel()

		scope := Of("acct_1")

		must.NoError(t, scope.Validate())
		test.EqOp(t, "acct_1", scope.Owner())
		test.False(t, scope.IsGlobal())
	})

	t.Run("an empty identifier names nobody", func(t *testing.T) {
		t.Parallel()

		// The whole point of the type: a lookup that came back empty must not
		// become a read of the global scope.
		scope := Of("")

		must.ErrorIs(t, scope.Validate(), ErrNoScope)
		test.False(t, scope.IsGlobal())
	})
}

func TestGlobal(t *testing.T) {
	t.Parallel()

	t.Run("is valid, owned by nobody", func(t *testing.T) {
		t.Parallel()

		scope := Global()

		must.NoError(t, scope.Validate())
		test.True(t, scope.IsGlobal())
		test.EqOp(t, "", scope.Owner())
	})

	t.Run("is not the zero value", func(t *testing.T) {
		t.Parallel()

		// If these were one value every forgotten scope would read the global
		// one, which is the silent widening this type exists to prevent.
		test.NotEqOp(t, Scope{}, Global())
	})

	t.Run("matches only itself", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, Global(), Global())
		test.NotEqOp(t, Global(), Of("acct_1"))
	})
}

func TestScope_Validate(t *testing.T) {
	t.Parallel()

	t.Run("the zero value is refused", func(t *testing.T) {
		t.Parallel()

		var scope Scope

		err := scope.Validate()
		must.ErrorIs(t, err, ErrNoScope)
		// Callers may check either the specific sentinel or the platform one.
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
	})
}

func TestScope_IsZero(t *testing.T) {
	t.Parallel()

	test.True(t, Scope{}.IsZero())
	test.False(t, Global().IsZero())
	test.False(t, Of("acct_1").IsZero())
}

func TestScope_Equality(t *testing.T) {
	t.Parallel()

	t.Run("same owner is the same scope", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, Of("acct_1"), Of("acct_1"))
		test.NotEqOp(t, Of("acct_1"), Of("acct_2"))
	})

	t.Run("is usable as a map key", func(t *testing.T) {
		t.Parallel()

		counts := map[Scope]int{}
		counts[Of("acct_1")]++
		counts[Of("acct_1")]++
		counts[Global()]++

		test.EqOp(t, 2, counts[Of("acct_1")])
		test.EqOp(t, 1, counts[Global()])
		test.MapLen(t, 2, counts)
	})
}

func TestFromOwner(t *testing.T) {
	t.Parallel()

	t.Run("round trips an owned scope", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, Of("acct_1"), FromOwner(Of("acct_1").Owner()))
	})

	t.Run("the empty identifier is the global scope", func(t *testing.T) {
		t.Parallel()

		// Unlike Of: this arrived from a column that was written, not from a
		// caller whose lookup may have failed.
		test.EqOp(t, Global(), FromOwner(""))
	})
}

func TestScope_String(t *testing.T) {
	t.Parallel()

	t.Run("renders each state distinguishably", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "<unset>", Scope{}.String())
		test.EqOp(t, "<global>", Global().String())
		test.EqOp(t, "acct_1", Of("acct_1").String())
	})

	t.Run("an owner named global is still distinguishable", func(t *testing.T) {
		t.Parallel()

		test.NotEqOp(t, Global().String(), Of("global").String())
	})
}

func TestScope_Value(t *testing.T) {
	t.Parallel()

	t.Run("binds the owner identifier", func(t *testing.T) {
		t.Parallel()

		value, err := Of("acct_1").Value()
		must.NoError(t, err)
		test.EqOp(t, "acct_1", value)
	})

	t.Run("global binds the empty identifier", func(t *testing.T) {
		t.Parallel()

		// The store writes it explicitly; a scope column has no default.
		value, err := Global().Value()
		must.NoError(t, err)
		test.EqOp(t, "", value)
	})

	t.Run("an unset scope refuses to bind", func(t *testing.T) {
		t.Parallel()

		// A predicate that lost its scope has to fail at the driver rather than
		// widen to the global scope's rows.
		value, err := Scope{}.Value()
		must.ErrorIs(t, err, ErrNoScope)
		test.Nil(t, value)
	})
}

func TestScope_Scan(t *testing.T) {
	t.Parallel()

	t.Run("reads a string column", func(t *testing.T) {
		t.Parallel()

		var scope Scope
		must.NoError(t, scope.Scan("acct_1"))
		test.EqOp(t, Of("acct_1"), scope)
	})

	t.Run("reads a bytes column", func(t *testing.T) {
		t.Parallel()

		var scope Scope
		must.NoError(t, scope.Scan([]byte("acct_1")))
		test.EqOp(t, Of("acct_1"), scope)
	})

	t.Run("the empty column value is the global scope", func(t *testing.T) {
		t.Parallel()

		var scope Scope
		must.NoError(t, scope.Scan(""))
		test.EqOp(t, Global(), scope)

		must.NoError(t, scope.Scan([]byte{}))
		test.EqOp(t, Global(), scope)
	})

	t.Run("a NULL is refused", func(t *testing.T) {
		t.Parallel()

		// The documented column is NOT NULL: a NULL means the schema is not the
		// one the queries were written against.
		var scope Scope
		must.ErrorIs(t, scope.Scan(nil), ErrUnscannableScope)
		must.ErrorIs(t, scope.Validate(), ErrNoScope)
	})

	t.Run("an unexpected type is refused", func(t *testing.T) {
		t.Parallel()

		var scope Scope
		must.ErrorIs(t, scope.Scan(42), ErrUnscannableScope)
	})
}

func TestScope_JSON(t *testing.T) {
	t.Parallel()

	t.Run("renders the owner identifier", func(t *testing.T) {
		t.Parallel()

		encoded, err := json.Marshal(Of("acct_1"))
		must.NoError(t, err)
		test.EqOp(t, `"acct_1"`, string(encoded))
	})

	t.Run("global renders as the empty identifier", func(t *testing.T) {
		t.Parallel()

		encoded, err := json.Marshal(Global())
		must.NoError(t, err)
		test.EqOp(t, `""`, string(encoded))
	})

	t.Run("an unset scope renders as null", func(t *testing.T) {
		t.Parallel()

		// Not "": that is Global's spelling, and conflating them makes a client
		// that omitted the field look like one that asked for the global scope.
		encoded, err := json.Marshal(Scope{})
		must.NoError(t, err)
		test.EqOp(t, "null", string(encoded))
	})

	t.Run("round trips every state", func(t *testing.T) {
		t.Parallel()

		for _, scope := range []Scope{Of("acct_1"), Global(), {}} {
			encoded, err := json.Marshal(scope)
			must.NoError(t, err)

			var decoded Scope
			must.NoError(t, json.Unmarshal(encoded, &decoded))
			test.EqOp(t, scope, decoded, test.Sprintf("round tripping %s", scope))
		}
	})

	t.Run("an absent field is the unset scope", func(t *testing.T) {
		t.Parallel()

		var payload struct {
			Scope Scope `json:"scope"`
		}

		must.NoError(t, json.Unmarshal([]byte(`{}`), &payload))
		must.ErrorIs(t, payload.Scope.Validate(), ErrNoScope)
	})

	t.Run("an explicit empty string is the global scope", func(t *testing.T) {
		t.Parallel()

		var scope Scope
		must.NoError(t, json.Unmarshal([]byte(`""`), &scope))
		test.EqOp(t, Global(), scope)
	})

	t.Run("a non-string is refused", func(t *testing.T) {
		t.Parallel()

		var scope Scope
		err := json.Unmarshal([]byte(`42`), &scope)
		must.Error(t, err)
		test.False(t, errors.Is(err, ErrNoScope))
	})
}

// codecHolder carries a Scope both ways a consumer's struct does.
type codecHolder struct {
	Pointer  *Scope `json:"pointer"           yaml:"pointer"`
	Field    Scope  `json:"field"             yaml:"field"`
	Optional Scope  `json:"optional,omitzero" yaml:"optional,omitempty"`
}

// testCodec encodes and decodes both a bare Scope and one inside a struct.
type testCodec struct {
	encode       func(*Scope) ([]byte, error)
	decode       func([]byte) (*Scope, error)
	encodeHolder func(*codecHolder) ([]byte, error)
	decodeHolder func([]byte) (*codecHolder, error)
	name         string
	// nullIsNil marks a format that spells the unset scope null, which is also
	// how it spells a nil pointer.
	nullIsNil bool
}

func decodeWith[T any](unmarshal func([]byte, any) error) func([]byte) (*T, error) {
	return func(data []byte) (*T, error) {
		var out T
		if err := unmarshal(data, &out); err != nil {
			return nil, err
		}

		return &out, nil
	}
}

func testCodecs() []testCodec {
	encodeGob := func(value any) ([]byte, error) {
		var buf bytes.Buffer
		err := gob.NewEncoder(&buf).Encode(value)

		return buf.Bytes(), err
	}
	decodeGob := func(data []byte, out any) error {
		return gob.NewDecoder(bytes.NewReader(data)).Decode(out)
	}

	bare, holder := cache.NewDefaultCodec[Scope](), cache.NewDefaultCodec[codecHolder]()

	return []testCodec{
		{
			name:         "cache default codec",
			encode:       bare.Encode,
			decode:       bare.Decode,
			encodeHolder: holder.Encode,
			decodeHolder: holder.Decode,
		},
		{
			name:         "gob",
			encode:       func(s *Scope) ([]byte, error) { return encodeGob(s) },
			decode:       decodeWith[Scope](decodeGob),
			encodeHolder: func(h *codecHolder) ([]byte, error) { return encodeGob(h) },
			decodeHolder: decodeWith[codecHolder](decodeGob),
		},
		{
			name:         "json",
			encode:       func(s *Scope) ([]byte, error) { return json.Marshal(s) },
			decode:       decodeWith[Scope](json.Unmarshal),
			encodeHolder: func(h *codecHolder) ([]byte, error) { return json.Marshal(h) },
			decodeHolder: decodeWith[codecHolder](json.Unmarshal),
			nullIsNil:    true,
		},
		{
			name:         "yaml",
			encode:       func(s *Scope) ([]byte, error) { return yaml.Marshal(s) },
			decode:       decodeWith[Scope](yaml.Unmarshal),
			encodeHolder: func(h *codecHolder) ([]byte, error) { return yaml.Marshal(h) },
			decodeHolder: decodeWith[codecHolder](yaml.Unmarshal),
			nullIsNil:    true,
		},
	}
}

func TestScope_Codecs(T *testing.T) {
	T.Parallel()

	for _, codec := range testCodecs() {
		T.Run(codec.name, func(t *testing.T) {
			t.Parallel()

			for _, scope := range []Scope{{}, Global(), Of("acct_1")} {
				t.Run(scope.String(), func(t *testing.T) {
					t.Parallel()

					encoded, err := codec.encode(&scope)
					must.NoError(t, err)

					decoded, err := codec.decode(encoded)
					must.NoError(t, err)
					must.NotNil(t, decoded)
					test.EqOp(t, scope, *decoded)

					encoded, err = codec.encodeHolder(&codecHolder{Field: scope, Optional: scope, Pointer: &scope})
					must.NoError(t, err)

					held, err := codec.decodeHolder(encoded)
					must.NoError(t, err)
					must.NotNil(t, held)
					test.EqOp(t, scope, held.Field)
					test.EqOp(t, scope, held.Optional)

					if codec.nullIsNil && scope == (Scope{}) {
						// null is a nil pointer to the decoder, which never asks Scope.
						test.Nil(t, held.Pointer)

						return
					}

					must.NotNil(t, held.Pointer)
					test.EqOp(t, scope, *held.Pointer)
				})
			}

			t.Run("unset and global encode differently", func(t *testing.T) {
				t.Parallel()

				unset, global := Scope{}, Global()

				encodedUnset, err := codec.encode(&unset)
				must.NoError(t, err)
				encodedGlobal, err := codec.encode(&global)
				must.NoError(t, err)

				test.NotEq(t, encodedUnset, encodedGlobal)
			})

			t.Run("garbage is refused", func(t *testing.T) {
				t.Parallel()

				_, err := codec.decode([]byte("{\xff not a scope"))
				test.Error(t, err)
			})
		})
	}

	T.Run("an entry cached before MarshalBinary existed still reads as unset", func(t *testing.T) {
		t.Parallel()

		// 0xa0 is CBOR's empty map, which every scope used to encode to. The CBOR
		// library gives UnmarshalBinary only byte strings, so Scope cannot refuse
		// it. Pinned because UnmarshalBinary's documentation tells consumers so.
		decoded, err := cache.NewDefaultCodec[Scope]().Decode([]byte{0xa0})
		must.NoError(t, err)
		test.EqOp(t, Scope{}, *decoded)
	})
}

func TestScope_MarshalBinary(t *testing.T) {
	t.Parallel()

	t.Run("writes a tag and the owner", func(t *testing.T) {
		t.Parallel()

		// Pinned: these bytes sit in shared caches across deployments.
		for expected, scope := range map[string]Scope{
			"\x00":       {},
			"\x01":       Global(),
			"\x02acct_1": Of("acct_1"),
		} {
			encoded, err := scope.MarshalBinary()
			must.NoError(t, err)
			test.EqOp(t, expected, string(encoded))
		}
	})
}

func TestScope_UnmarshalBinary(t *testing.T) {
	t.Parallel()

	t.Run("refuses anything MarshalBinary does not write", func(t *testing.T) {
		t.Parallel()

		for _, data := range []string{"", "\x00acct_1", "\x01acct_1", "\x02", "\x03", "acct_1"} {
			scope := Of("before")
			test.Error(t, scope.UnmarshalBinary([]byte(data)), test.Sprintf("decoding %q", data))
			test.EqOp(t, Of("before"), scope)
		}
	})
}

func TestScope_YAML(t *testing.T) {
	t.Parallel()

	t.Run("renders as JSON does", func(t *testing.T) {
		t.Parallel()

		for expected, scope := range map[string]Scope{
			"null\n":   {},
			"\"\"\n":   Global(),
			"acct_1\n": Of("acct_1"),
		} {
			encoded, err := yaml.Marshal(scope)
			must.NoError(t, err)
			test.EqOp(t, expected, string(encoded))
		}
	})

	t.Run("an owner containing a newline survives", func(t *testing.T) {
		t.Parallel()

		// yaml.v3 writes these as block scalars when handed the plain string, and
		// reads the first back as "", which is Global. The last is not UTF-8.
		for _, owner := range []string{"\n", "\na", "\n\n", "\ta\nb", "a\nb", "a\n", "\xff\n"} {
			in := codecHolder{Field: Of(owner), Optional: Of(owner)}

			encoded, err := yaml.Marshal(in)
			must.NoError(t, err)

			var out codecHolder
			test.NoError(t, yaml.Unmarshal(encoded, &out), test.Sprintf("decoding owner %q", owner))
			test.EqOp(t, in, out, test.Sprintf("round tripping owner %q", owner))
		}
	})

	t.Run("omitempty leaves out only the unset scope", func(t *testing.T) {
		t.Parallel()

		type optional struct {
			Scope Scope `yaml:"scope,omitempty"`
		}

		for expected, scope := range map[string]Scope{
			"{}\n":            {},
			"scope: \"\"\n":   Global(),
			"scope: acct_1\n": Of("acct_1"),
		} {
			encoded, err := yaml.Marshal(optional{Scope: scope})
			must.NoError(t, err)
			test.EqOp(t, expected, string(encoded))

			var decoded optional
			must.NoError(t, yaml.Unmarshal(encoded, &decoded))
			test.EqOp(t, scope, decoded.Scope)
		}
	})

	t.Run("an absent field is the unset scope", func(t *testing.T) {
		t.Parallel()

		var holder codecHolder
		must.NoError(t, yaml.Unmarshal([]byte("{}"), &holder))
		test.EqOp(t, Scope{}, holder.Field)
	})

	t.Run("a null handed to UnmarshalYAML is the unset scope", func(t *testing.T) {
		t.Parallel()

		// yaml.v3 skips the call for a null; another library may not.
		scope := Of("before")
		must.NoError(t, scope.UnmarshalYAML(func(any) error { return nil }))
		test.EqOp(t, Scope{}, scope)
	})

	t.Run("a non-string is refused", func(t *testing.T) {
		t.Parallel()

		for _, document := range []string{"42", "true", "1.5", "2026-01-01", "[acct_1]", "{owner: acct_1}", "{}", "{a: 1, a: 2}"} {
			scope := Of("before")
			test.Error(t, yaml.Unmarshal([]byte(document), &scope), test.Sprintf("decoding %q", document))
			test.EqOp(t, Of("before"), scope)
		}
	})
}
