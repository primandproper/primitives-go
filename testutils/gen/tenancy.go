package gen

import (
	"github.com/primandproper/primitives-go/v3/tenancy"

	"pgregory.net/rapid"
)

// OwnerID generates a non-empty owner identifier: any valid UTF-8 string,
// including ones that look like other things to a codec ("null", "~", "true",
// "0x1", leading and trailing whitespace).
//
// It stops at valid UTF-8 because a Scope's owner is a TEXT column and a JSON
// string, and neither carries arbitrary bytes; a codec that mangles invalid
// UTF-8 is not wrong to.
func OwnerID() *rapid.Generator[string] {
	return rapid.OneOf(
		rapid.StringN(1, -1, -1),
		// Spellings a text format might read as something other than a string.
		// Drawn explicitly because a uniform string generator reaches them
		// almost never, and they are where a YAML or text codec goes wrong.
		rapid.SampledFrom([]string{"null", "Null", "NULL", "~", "true", "false", "yes", "no", "0", "1e3", "0x1", " ", "\"\"", "''", "-", "<global>", "<unset>"}),
	)
}

// Scope generates every tenancy.Scope there is: the unset zero value, Global,
// and a scope owned by an arbitrary identifier.
//
// The unset scope is included deliberately. It is the value most codecs get
// wrong, because it has to stay distinct from Global, whose stored owner is
// the same empty string.
func Scope() *rapid.Generator[tenancy.Scope] {
	return rapid.OneOf(
		rapid.Just(tenancy.Scope{}),
		rapid.Just(tenancy.Global()),
		rapid.Map(OwnerID(), tenancy.Of),
	)
}

// KnownScope generates a tenancy.Scope that names something: Global, or one
// owned by an arbitrary identifier. It is Scope without the unset value, for
// the paths that refuse an unset scope by design, such as Value.
func KnownScope() *rapid.Generator[tenancy.Scope] {
	return rapid.OneOf(
		rapid.Just(tenancy.Global()),
		rapid.Map(OwnerID(), tenancy.Of),
	)
}
