/*
Package duration defines the type the rest of the module names as
config.Duration.

It lives here rather than in config for the reason internal/secret does: config
imports encoding, encoding imports observability, and observability's own
pillar configs hold durations of their own (an exporter's timeout, a metrics
collection interval). A type every config in the module uses has to sit beneath
all of them.

Code outside the observability tree spells it config.Duration, which is an alias
for this type rather than a second one; the methods, and the doc that matters,
are here.
*/
package duration

import (
	"bytes"
	"encoding"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// Duration is a span of time held by a configuration struct: a timeout, an
// interval, a TTL. Every duration field in this module's configs is one.
//
// It is read and written as a Go duration string ("10m", "1h30m", "250ms") in
// JSON, YAML, TOML and the environment alike, so the same config means the same
// thing whichever of them it is written in, and a rendered file loads back to
// the value it was rendered from. A bare time.Duration is a string in YAML and
// the environment but integer nanoseconds in JSON, where "cacheTTL": 300 is
// three hundred nanoseconds.
//
// A number where a duration is expected is an error rather than a guess at a
// unit: a JSON number of any value, and in the text formats any number but 0,
// which time.ParseDuration accepts without a unit because every unit agrees on
// it.
//
// It converts to and from time.Duration as any named type does, and Duration()
// is the conversion spelled as a method.
type Duration time.Duration

var (
	_ fmt.Stringer             = Duration(0)
	_ encoding.TextMarshaler   = Duration(0)
	_ encoding.TextUnmarshaler = (*Duration)(nil)
	_ json.Unmarshaler         = (*Duration)(nil)
)

// Duration returns d as a time.Duration.
func (d Duration) Duration() time.Duration {
	return time.Duration(d)
}

// String returns d as time.Duration formats it, "10m0s" for ten minutes.
func (d Duration) String() string {
	return time.Duration(d).String()
}

// MarshalText writes d as time.Duration formats it. It is what JSON, YAML and
// TOML all encode a Duration with, so each writes a string.
func (d Duration) MarshalText() ([]byte, error) {
	return []byte(d.String()), nil
}

// UnmarshalText reads a Go duration string, as time.ParseDuration does. It is
// what YAML, TOML and the environment decode a Duration with, and what
// UnmarshalJSON hands a JSON string to.
func (d *Duration) UnmarshalText(text []byte) error {
	parsed, err := time.ParseDuration(string(text))
	if err != nil {
		if _, numeric := strconv.ParseFloat(string(text), 64); numeric == nil {
			return fmt.Errorf("duration %q has no unit: write a Go duration string such as %q or %q", text, string(text)+"s", "1h30m")
		}

		return fmt.Errorf("invalid duration %q: write a Go duration string such as %q or %q", text, "10m", "1h30m")
	}

	*d = Duration(parsed)

	return nil
}

// UnmarshalJSON reads a JSON string as UnmarshalText does, and rejects a JSON
// number: integer nanoseconds is what encoding/json reads into a bare
// time.Duration, and a person writing 300 rarely means three hundred of them.
// A JSON null leaves d as it is, as encoding/json does for every type.
func (d *Duration) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)

	switch {
	case bytes.Equal(trimmed, []byte("null")):
		return nil
	case len(trimmed) > 0 && trimmed[0] == '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return fmt.Errorf("reading duration: %w", err)
		}

		return d.UnmarshalText([]byte(text))
	default:
		return fmt.Errorf("duration %s is a JSON %s: write a Go duration string such as %q or %q", trimmed, jsonKind(trimmed), "10m", "1h30m")
	}
}

// jsonKind names the kind of JSON value data holds, for UnmarshalJSON's error.
func jsonKind(data []byte) string {
	switch {
	case len(data) == 0:
		return "nothing"
	case data[0] == '{':
		return "object"
	case data[0] == '[':
		return "array"
	case data[0] == 't' || data[0] == 'f':
		return "boolean"
	default:
		return "number"
	}
}
