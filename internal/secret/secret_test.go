package secret

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.yaml.in/yaml/v4"
)

const value = "hunter2-do-not-print"

// holder is shaped like a config in this module: a Secret field tagged the way
// every one of them is, beside a field that is not a secret.
type holder struct {
	Password Secret `json:"password,omitzero" yaml:"password,omitempty"`
	Untagged Secret
	Name     string   `json:"name"              yaml:"name"`
	Rotated  []Secret `json:"rotated,omitempty" yaml:"rotated,omitempty"`
}

func sampleHolder() holder {
	return holder{Password: value, Rotated: []Secret{value}, Untagged: value, Name: "app"}
}

func TestSecret_Reveal(t *testing.T) {
	t.Parallel()

	test.EqOp(t, value, Secret(value).Reveal())
	test.EqOp(t, "", Secret("").Reveal())
}

func TestSecret_Printing(T *testing.T) {
	T.Parallel()

	T.Run("String, GoString and LogValue are the redaction", func(t *testing.T) {
		t.Parallel()

		s := Secret(value)

		test.EqOp(t, Redacted, s.String())
		test.EqOp(t, Redacted, s.GoString())
		test.EqOp(t, Redacted, s.LogValue().String())
	})

	T.Run("no fmt verb prints the value, alone or in a struct", func(t *testing.T) {
		t.Parallel()

		h := sampleHolder()

		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%t", "%10.3s"} {
			for _, arg := range []any{Secret(value), h, &h} {
				out := fmt.Sprintf(format, arg)

				test.StrNotContains(t, out, value, test.Sprintf("%s of %T", format, arg))
				test.StrNotContains(t, out, fmt.Sprintf("%x", value), test.Sprintf("%s of %T", format, arg))
			}
		}

		test.EqOp(t, Redacted+" "+Redacted, fmt.Sprintf("%v %s", Secret(value), Secret(value)))
		test.EqOp(t, `"[REDACTED]"`, fmt.Sprintf("%q", Secret(value)))
		test.StrContains(t, fmt.Sprintf("%+v", h), "Password:"+Redacted)
	})

	T.Run("slog shows the redaction", func(t *testing.T) {
		t.Parallel()

		var out bytes.Buffer

		text := slog.New(slog.NewTextHandler(&out, nil))
		text.Info("loaded", "password", Secret(value), "config", sampleHolder())

		jsonLogger := slog.New(slog.NewJSONHandler(&out, nil))
		jsonLogger.Info("loaded", "password", Secret(value), "config", sampleHolder())

		test.StrNotContains(t, out.String(), value)
		test.StrContains(t, out.String(), "password="+Redacted)
		test.StrContains(t, out.String(), `"password":"`+Redacted+`"`)
	})
}

func TestSecret_Marshaling(T *testing.T) {
	T.Parallel()

	T.Run("JSON leaves a tagged field out and writes nothing for the rest", func(t *testing.T) {
		t.Parallel()

		out, err := json.Marshal(sampleHolder())
		must.NoError(t, err)

		test.StrNotContains(t, string(out), value)
		test.StrNotContains(t, string(out), `"password"`)
		test.StrContains(t, string(out), `"Untagged":""`)
		test.StrContains(t, string(out), `"rotated":[""]`)
	})

	T.Run("YAML leaves a tagged field out and writes nothing for the rest", func(t *testing.T) {
		t.Parallel()

		out, err := yaml.Marshal(sampleHolder())
		must.NoError(t, err)

		test.StrNotContains(t, string(out), value)
		test.StrNotContains(t, string(out), "password:")
		test.StrContains(t, string(out), `untagged: ""`)
	})

	T.Run("TOML writes the empty string", func(t *testing.T) {
		t.Parallel()

		var out bytes.Buffer
		must.NoError(t, toml.NewEncoder(&out).Encode(sampleHolder()))

		test.StrNotContains(t, out.String(), value)
		test.StrContains(t, out.String(), `Password = ""`)
	})

	T.Run("IsZero is true whatever the value", func(t *testing.T) {
		t.Parallel()

		test.True(t, Secret(value).IsZero())
		test.True(t, Secret("").IsZero())
	})
}

func TestSecret_Unmarshaling(T *testing.T) {
	T.Parallel()

	T.Run("JSON", func(t *testing.T) {
		t.Parallel()

		var h holder
		must.NoError(t, json.Unmarshal([]byte(`{"password":"`+value+`","rotated":["a","b"]}`), &h))

		test.EqOp(t, value, h.Password.Reveal())
		test.Eq(t, []Secret{"a", "b"}, h.Rotated)
	})

	T.Run("YAML", func(t *testing.T) {
		t.Parallel()

		var h holder
		must.NoError(t, yaml.Unmarshal([]byte("password: "+value+"\nrotated: [a, b]\n"), &h))

		test.EqOp(t, value, h.Password.Reveal())
		test.Eq(t, []Secret{"a", "b"}, h.Rotated)
	})

	T.Run("TOML", func(t *testing.T) {
		t.Parallel()

		var h holder
		_, err := toml.NewDecoder(strings.NewReader(`Password = "` + value + `"` + "\n" + `Rotated = ["a", "b"]` + "\n")).Decode(&h)
		must.NoError(t, err)

		test.EqOp(t, value, h.Password.Reveal())
		test.Eq(t, []Secret{"a", "b"}, h.Rotated)
	})
}
