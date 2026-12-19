package config

import (
	"github.com/primandproper/primitives-go/v3/internal/secret"
)

// Secret is a credential held by a configuration struct: a password, an API key,
// a signing key, a connection string carrying either. Every credential field in
// this module is one.
//
// It loads like a string — from an environment variable, and from a JSON, YAML
// or TOML file — and it is never written like one:
//
//   - fmt prints "[REDACTED]" for every verb, and slog logs it, so neither a
//     %v, %+v or %#v of a config nor a structured log of one shows the value.
//     (A verb that is wrong for a pointer, %s or %d, makes fmt print what the
//     pointer points at with every method switched off; the type's own doc
//     has the detail. Print configs with %v.);
//   - JSON, YAML and TOML marshal it as the empty string, and its IsZero
//     reports true, so a field tagged json:",omitzero" and yaml:",omitempty" —
//     which every Secret field in this module is — is left out altogether.
//     TOML has no such option and writes "";
//   - RenderJSONFiles, RenderTOMLFiles and RenderYAMLFiles leave it out of the
//     file in all three formats, unless WithSecretsRevealed asks for it.
//
// Reveal is the one way to the value, and it is a method call rather than a
// conversion so that every use of a credential can be found by searching for it.
//
// It is an alias because the type has to sit beneath the observability
// packages, which config imports and whose own configs hold credentials; it is
// one type, and this is its name.
type Secret = secret.Secret
