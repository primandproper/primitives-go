package config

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
