package duration_test

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/testutils/gen"

	"github.com/BurntSushi/toml"
	"github.com/caarlos0/env/v11"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.yaml.in/yaml/v4"
	"pgregory.net/rapid"
)

// durationHolder is a Duration inside a struct, which is how one reaches a codec
// in practice. No omitempty: zero has to make the trip too.
type durationHolder struct {
	Value config.Duration `env:"VALUE" json:"value" toml:"value" yaml:"value"`
}

// durationCodecs are the four ways a config's duration is written and read
// back. Each returns the decoded holder and the text the value was written as.
var durationCodecs = map[string]func(t *rapid.T, in durationHolder) (durationHolder, string){
	"json": func(t *rapid.T, in durationHolder) (durationHolder, string) {
		encoded, err := json.Marshal(in)
		must.NoError(t, err)

		var out durationHolder
		must.NoError(t, json.Unmarshal(encoded, &out))

		return out, string(encoded)
	},
	"yaml": func(t *rapid.T, in durationHolder) (durationHolder, string) {
		encoded, err := yaml.Marshal(in)
		must.NoError(t, err)

		var out durationHolder
		must.NoError(t, yaml.Unmarshal(encoded, &out))

		return out, string(encoded)
	},
	"toml": func(t *rapid.T, in durationHolder) (durationHolder, string) {
		var encoded bytes.Buffer
		must.NoError(t, toml.NewEncoder(&encoded).Encode(in))

		var out durationHolder
		_, err := toml.Decode(encoded.String(), &out)
		must.NoError(t, err)

		return out, encoded.String()
	},
	"env": func(t *rapid.T, in durationHolder) (durationHolder, string) {
		text, err := in.Value.MarshalText()
		must.NoError(t, err)

		var out durationHolder
		must.NoError(t, env.ParseWithOptions(&out, env.Options{Environment: map[string]string{"VALUE": string(text)}}))

		return out, string(text)
	},
}

func TestProperty_Duration_RoundTrip(T *testing.T) {
	T.Parallel()

	for name, roundTrip := range durationCodecs {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			rapid.Check(t, func(rt *rapid.T) {
				in := durationHolder{Value: gen.Duration().Draw(rt, "duration")}

				out, written := roundTrip(rt, in)

				test.EqOp(rt, in.Value, out.Value)
				test.StrContains(rt, written, time.Duration(in.Value).String(), test.Sprint("written as the duration string"))
			})
		})
	}
}

func TestProperty_Duration_JSONNumbersAreRejected(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		number := rapid.OneOf(
			rapid.Map(rapid.Int64(), func(n int64) string { return strconv.FormatInt(n, 10) }),
			rapid.Map(rapid.Float64(), func(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }),
		).Draw(rt, "number")

		if !json.Valid([]byte(number)) {
			rt.Skip("not a JSON number (NaN or infinity)")
		}

		var out durationHolder

		err := json.Unmarshal([]byte(`{"value":`+number+`}`), &out)
		must.Error(rt, err)
		test.StrContains(rt, err.Error(), "write a Go duration string")
		test.EqOp(rt, config.Duration(0), out.Value)
	})
}

func TestProperty_Duration_UnitlessNumbersAreRejected(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.Int64().Filter(func(n int64) bool { return n != 0 }).Draw(rt, "n")

		var d config.Duration

		err := d.UnmarshalText([]byte(strconv.FormatInt(n, 10)))
		must.Error(rt, err)
		test.StrContains(rt, err.Error(), "has no unit")
	})
}
