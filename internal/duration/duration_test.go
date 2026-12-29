package duration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/caarlos0/env/v11"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.yaml.in/yaml/v4"
)

// holder is shaped like a config in this module: a Duration, an optional one,
// and a field that is not a duration.
type holder struct {
	Interval *Duration `env:"INTERVAL" json:"interval,omitempty" toml:"interval,omitempty" yaml:"interval,omitempty"`
	Name     string    `env:"NAME"     json:"name,omitempty"     toml:"name,omitempty"     yaml:"name,omitempty"`
	Timeout  Duration  `env:"TIMEOUT"  json:"timeout,omitempty"  toml:"timeout,omitempty"  yaml:"timeout,omitempty"`
}

func sampleHolder() holder {
	return holder{Timeout: Duration(10 * time.Minute), Interval: new(Duration(1500 * time.Millisecond)), Name: "app"}
}

func TestDuration_Conversion(t *testing.T) {
	t.Parallel()

	test.EqOp(t, 90*time.Second, Duration(90*time.Second).Duration())
	test.EqOp(t, 90*time.Second, time.Duration(Duration(90*time.Second)))
	test.EqOp(t, "1m30s", Duration(90*time.Second).String())
	test.EqOp(t, "0s", Duration(0).String())
	test.EqOp(t, "{1m30s}", fmt.Sprintf("%v", struct{ D Duration }{Duration(90 * time.Second)}))
}

func TestDuration_Marshaling(T *testing.T) {
	T.Parallel()

	T.Run("JSON writes a duration string", func(t *testing.T) {
		t.Parallel()

		out, err := json.Marshal(sampleHolder())
		must.NoError(t, err)

		test.EqOp(t, `{"interval":"1.5s","name":"app","timeout":"10m0s"}`, string(out))
	})

	T.Run("YAML writes a duration string", func(t *testing.T) {
		t.Parallel()

		out, err := yaml.Marshal(sampleHolder())
		must.NoError(t, err)

		test.EqOp(t, "interval: 1.5s\nname: app\ntimeout: 10m0s\n", string(out))
	})

	T.Run("TOML writes a duration string", func(t *testing.T) {
		t.Parallel()

		var out bytes.Buffer
		must.NoError(t, toml.NewEncoder(&out).Encode(sampleHolder()))

		test.StrContains(t, out.String(), `timeout = "10m0s"`)
		test.StrContains(t, out.String(), `interval = "1.5s"`)
	})

	T.Run("omitempty leaves an unset one out", func(t *testing.T) {
		t.Parallel()

		out, err := json.Marshal(holder{Name: "app"})
		must.NoError(t, err)
		test.EqOp(t, `{"name":"app"}`, string(out))

		yamlOut, err := yaml.Marshal(holder{Name: "app"})
		must.NoError(t, err)
		test.EqOp(t, "name: app\n", string(yamlOut))
	})
}

func TestDuration_Unmarshaling(T *testing.T) {
	T.Parallel()

	want := sampleHolder()

	T.Run("JSON", func(t *testing.T) {
		t.Parallel()

		var h holder
		must.NoError(t, json.Unmarshal([]byte(`{"timeout":"10m","interval":"1500ms","name":"app"}`), &h))
		test.Eq(t, want, h)
	})

	T.Run("YAML", func(t *testing.T) {
		t.Parallel()

		var h holder
		must.NoError(t, yaml.Unmarshal([]byte("timeout: 10m\ninterval: 1500ms\nname: app\n"), &h))
		test.Eq(t, want, h)
	})

	T.Run("TOML", func(t *testing.T) {
		t.Parallel()

		var h holder
		_, err := toml.Decode("timeout = \"10m\"\ninterval = \"1500ms\"\nname = \"app\"\n", &h)
		must.NoError(t, err)
		test.Eq(t, want, h)
	})

	T.Run("environment", func(t *testing.T) {
		t.Parallel()

		var h holder
		must.NoError(t, env.ParseWithOptions(&h, env.Options{
			Environment: map[string]string{"TIMEOUT": "10m", "INTERVAL": "1500ms", "NAME": "app"},
		}))
		test.Eq(t, want, h)
	})

	T.Run("JSON null leaves the field alone", func(t *testing.T) {
		t.Parallel()

		h := holder{Timeout: Duration(time.Second)}
		must.NoError(t, json.Unmarshal([]byte(`{"timeout":null,"interval":null}`), &h))

		test.EqOp(t, Duration(time.Second), h.Timeout)
		test.Nil(t, h.Interval)
	})

	T.Run("zero needs no unit", func(t *testing.T) {
		t.Parallel()

		var h holder
		must.NoError(t, yaml.Unmarshal([]byte("timeout: 0\n"), &h))
		test.EqOp(t, Duration(0), h.Timeout)

		must.NoError(t, json.Unmarshal([]byte(`{"timeout":"0"}`), &h))
		test.EqOp(t, Duration(0), h.Timeout)
	})
}

func TestDuration_RejectsNumbers(T *testing.T) {
	T.Parallel()

	T.Run("a JSON number is an error that says to write a string", func(t *testing.T) {
		t.Parallel()

		for _, number := range []string{"300", "0", "-5", "1.5", "6e10"} {
			var h holder

			err := json.Unmarshal([]byte(`{"timeout":`+number+`}`), &h)
			must.Error(t, err, must.Sprint(number))
			test.StrContains(t, err.Error(), "is a JSON number", test.Sprint(number))
			test.StrContains(t, err.Error(), "write a Go duration string", test.Sprint(number))
			test.EqOp(t, Duration(0), h.Timeout, test.Sprint(number))
		}
	})

	T.Run("other JSON kinds are named", func(t *testing.T) {
		t.Parallel()

		for value, kind := range map[string]string{"true": "boolean", "{}": "object", "[]": "array"} {
			var h holder

			err := json.Unmarshal([]byte(`{"timeout":`+value+`}`), &h)
			must.Error(t, err)
			test.StrContains(t, err.Error(), "is a JSON "+kind)
		}
	})

	T.Run("a number without a unit is an error that suggests one", func(t *testing.T) {
		t.Parallel()

		var h holder

		yamlErr := yaml.Unmarshal([]byte("timeout: 300\n"), &h)
		must.Error(t, yamlErr)
		test.StrContains(t, yamlErr.Error(), `duration "300" has no unit`)
		test.StrContains(t, yamlErr.Error(), `"300s"`)

		_, tomlErr := toml.Decode("timeout = 300\n", &h)
		must.Error(t, tomlErr)
		test.StrContains(t, tomlErr.Error(), `duration "300" has no unit`)

		envErr := env.ParseWithOptions(&h, env.Options{Environment: map[string]string{"TIMEOUT": "300"}})
		must.Error(t, envErr)
		test.StrContains(t, envErr.Error(), `duration "300" has no unit`)

		jsonErr := json.Unmarshal([]byte(`{"timeout":"300"}`), &h)
		must.Error(t, jsonErr)
		test.StrContains(t, jsonErr.Error(), `duration "300" has no unit`)
	})

	T.Run("anything else unparseable is an error", func(t *testing.T) {
		t.Parallel()

		var d Duration

		err := d.UnmarshalText([]byte("ten minutes"))
		must.Error(t, err)
		test.True(t, strings.HasPrefix(err.Error(), `invalid duration "ten minutes"`), test.Sprint(err))
	})
}
