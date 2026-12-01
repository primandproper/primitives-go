// Package secretsmock provides moq-generated mock implementations of the
// interfaces in the secrets package, for tests that need a SecretSource or a
// SecretWriter they control. It is a test double, not a provider: nothing in
// this module needs a secret store that lives and dies with the process, so
// there is no in-memory one.
package secretsmock

// Regenerate via `go generate ./secrets/mock/`.

//go:generate go tool github.com/matryer/moq -out secrets_mock.go -pkg secretsmock -rm -fmt goimports .. SecretSource:SecretSourceMock SecretWriter:SecretWriterMock
