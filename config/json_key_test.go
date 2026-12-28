//go:build goexperiment.jsonv2

package config

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	stderrors "errors"
	"io"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

var errJSONKeyLevel = errors.New("not a level")

type (
	// jsonKeyLevel refuses every value but "low", with an error that can be matched.
	jsonKeyLevel string

	// jsonKeyRange decodes itself through encoding/json, so what it returns for a
	// mismatch is positioned relative to its own value.
	jsonKeyRange struct {
		Min int
	}

	// jsonKeyV2Range is jsonKeyRange, decoding through encoding/json/v2.
	jsonKeyV2Range struct {
		Min int
	}

	jsonKeyWait struct {
		Wait Duration `json:"wait"`
	}

	jsonKeyConfig struct {
		M       map[string]jsonKeyWait  `json:"m"`
		Levels  map[jsonKeyLevel]string `json:"levels"`
		Level   jsonKeyLevel            `json:"level"`
		Secret  Secret                  `json:"secret"`
		Servers []jsonKeyWait           `json:"servers"`
		Waits   []Duration              `json:"waits"`
		Range   jsonKeyRange            `json:"range"`
		DB      jsonKeyWait             `json:"db"`
		Port    int                     `json:"port"`
	}
)

func (l *jsonKeyLevel) UnmarshalText(text []byte) error {
	if string(text) != "low" {
		return errJSONKeyLevel
	}

	*l = jsonKeyLevel(text)

	return nil
}

func (r *jsonKeyRange) UnmarshalJSON(data []byte) error {
	var raw struct {
		Min int `json:"min"`
	}

	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	r.Min = raw.Min

	return nil
}

func (r *jsonKeyV2Range) UnmarshalJSON(data []byte) error {
	var raw struct {
		Min int `json:"min"`
	}

	if err := jsonv2.Unmarshal(data, &raw); err != nil {
		return err
	}

	r.Min = raw.Min

	return nil
}

func loadJSONKeyConfig(t *testing.T, contents string) (*jsonKeyConfig, error) {
	t.Helper()

	return LoadFromJSONFile[jsonKeyConfig](t.Context(), writeConfigFile(t, "c.json", contents))
}

func TestLoadFromJSONFile_NamesTheKey(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		contents string
		key      string
		reason   string
	}{
		"in a struct":                        {`{"db": {"wait": 5000000000}}`, "db.wait", "write a Go duration string"},
		"in a map":                           {`{"m": {"x": {"wait": "5"}}}`, "m.x.wait", "write a Go duration string"},
		"in a map, under a key to escape":    {`{"m": {"a/b~c": {"wait": "5"}}}`, "m.a/b~c.wait", "write a Go duration string"},
		"an array element":                   {`{"waits": ["1s", "2s", 3]}`, "waits.2", "write a Go duration string"},
		"in an array element":                {`{"servers": [{"wait": "1s"}, {"wait": 3}]}`, "servers.1.wait", "write a Go duration string"},
		"another type's UnmarshalText":       {`{"level": "high"}`, "level", errJSONKeyLevel.Error()},
		"a map key":                          {`{"levels": {"high": "x"}}`, "levels.high", errJSONKeyLevel.Error()},
		"a type's own encoding/json error":   {`{"range": {"min": "x"}}`, "range", "cannot unmarshal string"},
		"the first of several":               {`{"db": {"wait": 1}, "waits": [2]}`, "db.wait", "duration 1 is"},
		"with trailing data after the value": {`{"db": {"wait": 1}} {`, "db.wait", "duration 1 is"},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, err := loadJSONKeyConfig(t, tc.contents)
			must.Error(t, err)
			test.Nil(t, cfg)
			test.StrContains(t, err.Error(), `key "`+tc.key+`": `)
			test.StrContains(t, err.Error(), tc.reason)
		})
	}

	T.Run("keeps the error reachable", func(t *testing.T) {
		t.Parallel()

		_, err := loadJSONKeyConfig(t, `{"level": "high"}`)
		test.ErrorIs(t, err, errJSONKeyLevel)

		_, err = loadJSONKeyConfig(t, `{"range": {"min": "x"}}`)
		mismatch, ok := stderrors.AsType[*json.UnmarshalTypeError](err)
		must.True(t, ok)
		test.EqOp(t, "min", mismatch.Field)
	})

	T.Run("once, where encoding/json names it already", func(t *testing.T) {
		t.Parallel()

		for contents, key := range map[string]string{
			`{"port": "x"}`:                        "port",
			`{"m": {"a": {"wait": "1s"}, "x": 5}}`: "m.x",
			`{"servers": [5]}`:                     "servers.0",
			`{"level": 5}`:                         "level",
		} {
			_, err := loadJSONKeyConfig(t, contents)
			must.Error(t, err)
			test.EqOp(t, 1, strings.Count(err.Error(), "jsonKeyConfig."+key+" "), test.Sprint(err))
			test.StrNotContains(t, err.Error(), `key "`)
		}
	})

	T.Run("not for a value of the wrong kind at the root", func(t *testing.T) {
		t.Parallel()

		_, err := loadJSONKeyConfig(t, `5`)
		must.Error(t, err)
		test.StrNotContains(t, err.Error(), `key "`)
	})

	T.Run("not for a syntax error, even past a bad value", func(t *testing.T) {
		t.Parallel()

		_, err := loadJSONKeyConfig(t, `{"db": {"wait": 5}, oops}`)
		_, ok := stderrors.AsType[*json.SyntaxError](err)
		test.True(t, ok)
		test.StrNotContains(t, err.Error(), "db.wait")

		_, err = loadJSONKeyConfig(t, `{"db": {"wait": 5}`)
		test.ErrorIs(t, err, io.ErrUnexpectedEOF)
		test.StrNotContains(t, err.Error(), "db.wait")
	})

	T.Run("without a secret's value", func(t *testing.T) {
		t.Parallel()

		for _, contents := range []string{
			`{"secret": 271828}`,
			`{"secret": ["271828"]}`,
			`{"secret": "271828", "db": {"wait": 5}}`,
		} {
			_, err := loadJSONKeyConfig(t, contents)
			must.Error(t, err)
			test.StrNotContains(t, err.Error(), "271828")
		}
	})

	T.Run("in full, for a mismatch a type's own method found", func(t *testing.T) {
		t.Parallel()

		type config struct {
			Range jsonKeyV2Range `json:"range"`
		}

		_, err := LoadFromJSONFile[config](t.Context(), writeConfigFile(t, "c.json", `{"range": {"min": "x"}}`))
		must.Error(t, err)
		test.StrContains(t, err.Error(), `key "range.min": `)
	})
}

// encoding/json/v2 refuses some values encoding/json decodes. Here it is a key
// that matches two fields only when case is ignored. The position of such a value
// must not be put on the error for another.
func TestLoadFromJSONFile_DoesNotNameAnotherKey(T *testing.T) {
	T.Parallel()

	type config struct {
		Lower string      `json:"host"`
		Upper string      `json:"HOST"`
		DB    jsonKeyWait `json:"db"`
	}

	load := func(t *testing.T, contents string) error {
		t.Helper()

		_, err := LoadFromJSONFile[config](t.Context(), writeConfigFile(t, "c.json", contents))

		return err
	}

	T.Run("the file is otherwise valid", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, load(t, `{"Host": "h", "db": {"wait": "5s"}}`))
	})

	for name, tc := range map[string]struct {
		contents string
		reason   string
	}{
		"for a later bad value": {`{"Host": "h", "db": {"wait": 5}}`, "duration 5 is a JSON number"},
		"for a later mismatch":  {`{"Host": "h", "db": 5}`, "cannot unmarshal number"},
		"for trailing data":     {`{"Host": "h", "db": {"wait": "5s"}} {`, "after the JSON value"},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			err := load(t, tc.contents)
			must.Error(t, err)
			test.StrContains(t, err.Error(), tc.reason)
			test.StrNotContains(t, err.Error(), `key "`)
		})
	}

	T.Run("and still names a bad value that comes first", func(t *testing.T) {
		t.Parallel()

		err := load(t, `{"db": {"wait": 5}, "Host": "h"}`)
		must.Error(t, err)
		test.StrContains(t, err.Error(), `key "db.wait": `)
	})
}
