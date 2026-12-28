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

	T.Run("drops space around IDs and keys", func(t *testing.T) {
		t.Parallel()

		var keys Keys
		must.NoError(t, keys.UnmarshalText([]byte(" k2 : AAAA ,\n\tk1:AQID\n")))
		test.MapEq(t, Keys{"k1": "AQID", "k2": "AAAA"}, keys)
	})

	for name, list := range map[string]string{
		"no ID":            "k1:AQID,hunter2hunter2",
		"an empty ID":      "k1:AQID,:hunter2hunter2",
		"only space as ID": "k1:AQID, :hunter2hunter2",
	} {
		T.Run("a key is not shown when it has "+name, func(t *testing.T) {
			t.Parallel()

			var keys Keys

			err := keys.UnmarshalText([]byte(list))
			must.ErrorContains(t, err, "key 2 of the list")
			test.StrNotContains(t, err.Error(), "hunter2")
			test.StrNotContains(t, err.Error(), "AQID")
			test.Nil(t, keys)
		})
	}
}

// Every format has to refuse a repeated ID, because whichever key it dropped would
// be missed only when something needed it.
func TestKeys_RepeatedID(T *testing.T) {
	T.Parallel()

	for name, unmarshal := range map[string]func(*Keys) error{
		"text": func(k *Keys) error { return k.UnmarshalText([]byte("k1:hunter2a,k1:hunter2b")) },
		"text with space": func(k *Keys) error {
			return k.UnmarshalText([]byte("k1:hunter2a, k1:hunter2b"))
		},
		"json": func(k *Keys) error { return json.Unmarshal([]byte(`{"k1":"hunter2a","k1":"hunter2b"}`), k) },
		"yaml": func(k *Keys) error { return yaml.Unmarshal([]byte("k1: hunter2a\nk1: hunter2b\n"), k) },
		"toml": func(k *Keys) error {
			var into struct{ Keys Keys }

			err := toml.Unmarshal([]byte("[keys]\nk1 = \"hunter2a\"\nk1 = \"hunter2b\"\n"), &into)
			*k = into.Keys

			return err
		},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			var keys Keys

			err := unmarshal(&keys)
			must.ErrorContains(t, err, "k1")
			test.StrNotContains(t, err.Error(), "hunter2")
		})
	}
}

func TestKeys_UnmarshalJSON(T *testing.T) {
	T.Parallel()

	T.Run("adds to what was there, and null clears it", func(t *testing.T) {
		t.Parallel()

		var keys Keys
		must.NoError(t, json.Unmarshal([]byte(`{"k1":"AQID"}`), &keys))
		must.NoError(t, json.Unmarshal([]byte(`{"k2":"AAAA"}`), &keys))
		test.MapEq(t, Keys{"k1": "AQID", "k2": "AAAA"}, keys)

		must.NoError(t, json.Unmarshal([]byte(`null`), &keys))
		test.MapEmpty(t, keys)
	})

	for name, contents := range map[string]string{
		"empty":         "",
		"cut off":       `{"k1":"AQID",`,
		"without an ID": `{1:"AQID"}`,
	} {
		T.Run("refuses an object that is "+name, func(t *testing.T) {
			t.Parallel()

			var keys Keys
			test.Error(t, keys.UnmarshalJSON([]byte(contents)))
			test.Nil(t, keys)
		})
	}
}

func TestKeys_UnmarshalYAML(T *testing.T) {
	T.Parallel()

	for name, contents := range map[string]string{
		"a string tag":     "k1: !!str AQID\n",
		"an alias":         "k0: &key AQID\nk1: *key\n",
		"a merge":          "<<: {k0: AAAA}\nk1: AQID\n",
		"untagged scalars": "k1: AQID\n2: 12345678\n",
	} {
		T.Run("reads "+name, func(t *testing.T) {
			t.Parallel()

			var keys Keys
			must.NoError(t, yaml.Unmarshal([]byte(contents), &keys))
			test.EqOp(t, "AQID", keys["k1"].Reveal())
		})
	}

	T.Run("refuses a mapping that contains itself", func(t *testing.T) {
		t.Parallel()

		var keys Keys
		test.Error(t, yaml.Unmarshal([]byte("&all\nk1: *all\n"), &keys))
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
		"JSON number":      {format: "json", contents: `{"keys":{"k1":867530986753098675309}}`},
		"YAML wrong tag":   {format: "yaml", contents: "keys: {k1: !!int hunter2hunter2}\n"},
		"YAML unknown tag": {format: "yaml", contents: "keys: {k1: !key hunter2hunter2}\n"},
		"YAML tagged ID":   {format: "yaml", contents: "keys: {!!int hunter2hunter2: k1}\n"},
		"YAML merged tag":  {format: "yaml", contents: "base: &b {k1: !!int hunter2hunter2}\nkeys: {<<: *b}\n"},
		"YAML aliased tag": {format: "yaml", contents: "base: &b !!int hunter2hunter2\nkeys: {k1: *b}\n"},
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
			test.StrNotContains(t, err.Error(), "8675309")
		})
	}
}
