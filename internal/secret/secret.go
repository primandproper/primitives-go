/*
Package secret defines the type the rest of the module names as config.Secret.

It lives here rather than in config because of where config sits in the import
graph: config imports encoding, encoding imports observability, and
observability's own pillar configs hold credentials of their own (pyroscope's
basic-auth password). A type every config in the module uses has to sit beneath
all of them, and a package with no imports is the only place that does.

Code outside the observability tree spells it config.Secret, which is an alias
for this type rather than a second one; the methods, and the doc that matters,
are here.
*/
package secret

import (
	"fmt"
	"io"
	"log/slog"
	"strconv"
)

// Redacted is what a Secret prints as, whatever its value.
const Redacted = "[REDACTED]"

// Secret is a credential held by a configuration struct: a password, an API key,
// a signing key, a connection string carrying either.
//
// It is read like a string — from an environment variable, and from a JSON,
// YAML or TOML file — and it is never written like one. Every way a config is
// printed or serialized either withholds it or shows Redacted:
//
//   - fmt prints Redacted for every verb, so %v, %+v and %#v of a struct
//     holding one cannot show it, and neither can a verb fmt considers wrong
//     for a string. One case is out of its reach: fmt reports a verb that is
//     wrong for some other value by printing that value with every method
//     switched off, Format included, so %s or %d of a struct holding a pointer
//     to a struct holding a Secret prints the value. Print configs with %v;
//   - slog logs Redacted, through LogValue;
//   - JSON, YAML and TOML marshal it as the empty string, and IsZero reports
//     true, so a field tagged json:",omitzero" or yaml:",omitempty" is left out
//     altogether. TOML has no such option; there it is written as "".
//
// Reveal is the one way to the value, and it is deliberately a method call
// rather than a conversion, so every use of a credential in the module can be
// found by searching for it. config.RenderJSONFiles and its siblings write the
// value only when asked to with config.WithSecretsRevealed.
type Secret string

var (
	_ fmt.Stringer   = Secret("")
	_ fmt.GoStringer = Secret("")
	_ fmt.Formatter  = Secret("")
	_ slog.LogValuer = Secret("")
)

// Reveal returns the secret's value.
func (s Secret) Reveal() string {
	return string(s)
}

// String returns Redacted.
func (Secret) String() string {
	return Redacted
}

// GoString returns Redacted, so %#v of a struct holding a Secret does not show it.
func (Secret) GoString() string {
	return Redacted
}

// Format writes Redacted for every verb, quoted for %q. Without it, a verb fmt
// considers wrong for a string, %d say, would print the raw value in its
// %!d(config.Secret=...) complaint: fmt reports a bad verb without consulting
// String.
func (Secret) Format(state fmt.State, verb rune) {
	if verb == 'q' {
		_, _ = io.WriteString(state, strconv.Quote(Redacted)) //nolint:errcheck // Format has no way to report a write error

		return
	}

	_, _ = io.WriteString(state, Redacted) //nolint:errcheck // Format has no way to report a write error
}

// LogValue returns Redacted, so a Secret logged through slog is not shown.
func (Secret) LogValue() slog.Value {
	return slog.StringValue(Redacted)
}

// IsZero always reports true. It is for encoders, not for callers:
// encoding/json's omitzero and yaml.v3's omitempty both consult it, and it is
// how a Secret field drops out of marshaled output. To ask whether a secret is
// set, compare Reveal() with "".
func (Secret) IsZero() bool {
	return true
}

// MarshalJSON writes the empty string. A field tagged omitzero is omitted
// before this is reached.
func (Secret) MarshalJSON() ([]byte, error) {
	return []byte(`""`), nil
}

// MarshalYAML writes the empty string. A field tagged omitempty is omitted
// before this is reached.
func (Secret) MarshalYAML() (any, error) {
	return "", nil
}

// MarshalText writes nothing. It is what TOML encodes a Secret with, as "", and
// what any other text-based encoder falls back to.
func (Secret) MarshalText() ([]byte, error) {
	return []byte{}, nil
}
