package argon2_test

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/argon2"

	"github.com/shoenig/test/must"
)

// Both benchmarks run at the default parameters.

func BenchmarkHashPassword(b *testing.B) {
	a := newAuthenticator(b, &argon2.Config{})
	ctx := b.Context()

	for b.Loop() {
		strSink, _ = a.HashPassword(ctx, examplePassword)
	}
}

func BenchmarkPasswordMatches(b *testing.B) {
	a := newAuthenticator(b, &argon2.Config{})
	ctx := b.Context()

	hash, err := a.HashPassword(ctx, examplePassword)
	must.NoError(b, err)

	for b.Loop() {
		boolSink, _ = a.PasswordMatches(ctx, hash, examplePassword)
	}
}

var (
	strSink  string
	boolSink bool
)
