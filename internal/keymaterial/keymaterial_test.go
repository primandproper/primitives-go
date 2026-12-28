package keymaterial

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/secret"

	"github.com/BurntSushi/toml"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.yaml.in/yaml/v4"
)

type (
	keyID    string
	material []byte
)

// sample encodes differently in the two alphabets, and needs padding.
var sample = []byte{0xfb, 0xff, 0xfe, 0x01}

func TestDecode(T *testing.T) {
	T.Parallel()

	for name, encoding := range map[string]*base64.Encoding{
		"standard":          base64.StdEncoding,
		"standard unpadded": base64.RawStdEncoding,
		"URL":               base64.URLEncoding,
		"URL unpadded":      base64.RawURLEncoding,
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			decoded, err := Decode[keyID, material](Keys{"k1": "AQID", "k2": secret.Secret(encoding.EncodeToString(sample))})
			must.NoError(t, err)
			test.Eq(t, map[keyID]material{"k1": {1, 2, 3}, "k2": sample}, decoded)
		})
	}

	for name, keys := range map[string]Keys{"nil": nil, "empty": {}} {
		T.Run("refuses no keys: "+name, func(t *testing.T) {
			t.Parallel()

			decoded, err := Decode[keyID, material](keys)
			test.ErrorIs(t, err, errors.ErrEmptyInputProvided)
			test.Nil(t, decoded)
		})
	}

	for name, tc := range map[string]struct {
		want  error
		value string
	}{
		"empty":              {value: "", want: errors.ErrEmptyInputParameter},
		"only a newline":     {value: "\n", want: errors.ErrEmptyInputParameter},
		"only padding":       {value: "=", want: errors.ErrUnrecognizedInputValue},
		"not base64":         {value: "hunter2!hunter2!", want: errors.ErrUnrecognizedInputValue},
		"both alphabets":     {value: "hunter2+hunter2_", want: errors.ErrUnrecognizedInputValue},
		"an impossible size": {value: "hunter2hunter2hun", want: errors.ErrUnrecognizedInputValue},
	} {
		T.Run("refuses a key that is "+name, func(t *testing.T) {
			t.Parallel()

			decoded, err := Decode[keyID, material](Keys{"k1": "AQID", "k2": secret.Secret(tc.value)})
			must.ErrorIs(t, err, tc.want)
			test.Nil(t, decoded)
			test.StrContains(t, err.Error(), `"k2"`)
			test.StrNotContains(t, err.Error(), "hunter2")
		})
	}
}

func TestKeys_UnmarshalText(T *testing.T) {
	T.Parallel()

	T.Run("replaces what was there", func(t *testing.T) {
		t.Parallel()

		keys := Keys{"k0": "AAAA"}
		must.NoError(t, keys.UnmarshalText([]byte("k1:AQID,k2:-_8=")))
		test.MapEq(t, Keys{"k1": "AQID", "k2": "-_8="}, keys)

		must.NoError(t, keys.UnmarshalText(nil))
		test.MapEmpty(t, keys)
	})

	T.Run("a key with no ID is not shown", func(t *testing.T) {
		t.Parallel()

		var keys Keys

		err := keys.UnmarshalText([]byte("k1:AQID,hunter2hunter2"))
		must.ErrorContains(t, err, "key 2 of the list")
		test.StrNotContains(t, err.Error(), "hunter2")
		test.StrNotContains(t, err.Error(), "AQID")
		test.Nil(t, keys)
	})
}

// A file that gives the wrong shape is where a decoder is likeliest to quote what
// it found, which here is a key.
func TestKeys_WrongShapeIsNotShown(T *testing.T) {
	T.Parallel()

	decoders := map[string]func(string, any) error{
		"json": func(s string, v any) error { return json.Unmarshal([]byte(s), v) },
		"yaml": func(s string, v any) error { return yaml.Unmarshal([]byte(s), v) },
		"toml": func(s string, v any) error { return toml.Unmarshal([]byte(s), v) },
	}

	for name, tc := range map[string]struct{ format, contents string }{
		"JSON string":      {format: "json", contents: `{"keys":"hunter2hunter2"}`},
		"JSON nested list": {format: "json", contents: `{"keys":{"k1":["hunter2hunter2"]}}`},
		"YAML string":      {format: "yaml", contents: "keys: hunter2hunter2\n"},
		"YAML list":        {format: "yaml", contents: "keys: [hunter2hunter2]\n"},
		"YAML nested list": {format: "yaml", contents: "keys: {k1: [hunter2hunter2]}\n"},
		"TOML string":      {format: "toml", contents: `keys = "hunter2hunter2"`},
		"TOML nested list": {format: "toml", contents: `keys = {k1 = ["hunter2hunter2"]}`},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			var into struct {
				Keys Keys `json:"keys" yaml:"keys"`
			}

			err := decoders[tc.format](tc.contents, &into)
			must.Error(t, err)
			test.StrNotContains(t, err.Error(), "hunter")
		})
	}
}
