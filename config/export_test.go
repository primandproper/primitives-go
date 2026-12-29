package config

import (
	"context"
	"reflect"

	"github.com/primandproper/primitives-go/v3/encoding"
)

// The conformance tests are in config_test, an external test package, because
// the config packages they import import this one for Secret. These are the
// unexported seams they reach through.

// ApplyEnvironmentForTest overlays environment onto cfg as the loaders do, with
// no options.
func ApplyEnvironmentForTest(cfg any, environment map[string]string) error {
	return applyEnvironment(cfg, newOptions(), environment)
}

// RevealSecretsForTest projects cfg as WithSecretsRevealed renders it.
func RevealSecretsForTest(cfg any) (any, error) {
	return projectSecrets(cfg, revealSecrets)
}

// OmitSecretsForTest projects cfg as render does by default.
func OmitSecretsForTest(cfg any) (any, error) {
	return projectSecrets(cfg, omitSecrets)
}

// UnknownVariablesForTest returns the variables in environment starting with
// prefix that WithStrict refuses for cfg.
func UnknownVariablesForTest(cfg any, prefix string, environment map[string]string) []string {
	return unknownVariables(cfg, newOptions(WithPrefix(prefix), WithStrict()), environment)
}

// UnknownKeysForTest returns the keys in contents that WithStrict refuses for a t.
func UnknownKeysForTest(ctx context.Context, contents []byte, ct encoding.ContentType, t reflect.Type) ([]string, error) {
	return unknownKeys(ctx, contents, ct, t)
}
