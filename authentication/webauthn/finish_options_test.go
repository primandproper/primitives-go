package webauthn_test

import (
	"bytes"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/webauthn"
	"github.com/primandproper/primitives-go/v3/authentication/webauthn/webauthntest"

	"github.com/go-webauthn/webauthn/protocol"
	gowebauthn "github.com/go-webauthn/webauthn/webauthn"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// A challenge is answerable only through the finish of the ceremony it was
// issued for, and a wrong attempt spends it.
func TestRelyingParty_ceremonyMismatch(T *testing.T) {
	T.Parallel()

	T.Run("a registration challenge is not a login", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		rp := newTestRelyingParty(t, newMemoryStore())
		user, authenticator := registered(t, rp)

		creation, err := rp.BeginRegistration(ctx, user)
		must.NoError(t, err)

		challenge := creation.Response.Challenge.String()

		credential, err := rp.FinishLogin(ctx, user, post(t, authenticator.Assert(t, challenge, user.handle)))
		test.ErrorIs(t, err, webauthn.ErrCeremonyMismatch)
		test.Nil(t, credential)

		// The mismatched attempt consumed it, so the right finish has nothing
		// left to answer.
		_, err = rp.FinishRegistration(ctx, user, post(t, authenticator.Register(t, challenge)))
		test.ErrorIs(t, err, webauthn.ErrSessionNotFound)
	})

	T.Run("a login challenge is not a registration", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		rp := newTestRelyingParty(t, newMemoryStore())
		user, authenticator := registered(t, rp)

		assertion, err := rp.BeginLogin(ctx, user)
		must.NoError(t, err)

		_, err = rp.FinishRegistration(ctx, user,
			post(t, authenticator.Register(t, assertion.Response.Challenge.String())))
		test.ErrorIs(t, err, webauthn.ErrCeremonyMismatch)
	})

	T.Run("a discoverable login challenge is not a named user's login", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		rp := newTestRelyingParty(t, newMemoryStore())
		user, authenticator := registered(t, rp)

		assertion, err := rp.BeginDiscoverableLogin(ctx)
		must.NoError(t, err)

		_, err = rp.FinishLogin(ctx, user,
			post(t, authenticator.Assert(t, assertion.Response.Challenge.String(), user.handle)))
		test.ErrorIs(t, err, webauthn.ErrCeremonyMismatch)
	})

	T.Run("a named user's login challenge is not a discoverable login", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		rp := newTestRelyingParty(t, newMemoryStore())
		user, authenticator := registered(t, rp)

		assertion, err := rp.BeginLogin(ctx, user)
		must.NoError(t, err)

		found, credential, err := rp.FinishDiscoverableLogin(ctx, handlerFor(user),
			post(t, authenticator.Assert(t, assertion.Response.Challenge.String(), user.handle)))
		test.ErrorIs(t, err, webauthn.ErrCeremonyMismatch)
		test.Nil(t, found)
		test.Nil(t, credential)
	})
}

// The step-up bypass: the user owns an unverified key A and a verified key B,
// the step-up login asked for B and for verification, and the client answers a
// plain login's challenge instead.
func TestRelyingParty_finishRequirements(T *testing.T) {
	T.Parallel()

	type fixture struct {
		rp         *webauthn.RelyingParty
		user       *testUser
		unverified *webauthntest.Authenticator
		verified   *webauthntest.Authenticator
	}

	newFixture := func(t *testing.T) *fixture {
		t.Helper()

		f := &fixture{
			rp:         newTestRelyingParty(t, newMemoryStore()),
			user:       newTestUser("user-one"),
			unverified: webauthntest.NewAuthenticator(t, testRPID, testOrigin, webauthntest.WithoutUserVerification()),
			verified:   webauthntest.NewAuthenticator(t, testRPID, testOrigin),
		}

		for _, authenticator := range []*webauthntest.Authenticator{f.unverified, f.verified} {
			stored := authenticator.Credential(t)
			f.user.add(&stored)
		}

		return f
	}

	// Every login finish, each answering a plain challenge of its own kind.
	finishes := map[string]func(
		*testing.T, *fixture, *webauthntest.Authenticator, ...webauthn.FinishOption,
	) (*webauthn.Credential, error){
		"FinishLogin": func(
			t *testing.T, f *fixture, a *webauthntest.Authenticator, opts ...webauthn.FinishOption,
		) (*webauthn.Credential, error) {
			t.Helper()

			assertion, err := f.rp.BeginLogin(t.Context(), f.user)
			must.NoError(t, err)

			return f.rp.FinishLogin(t.Context(), f.user,
				post(t, a.Assert(t, assertion.Response.Challenge.String(), f.user.handle)), opts...)
		},
		"FinishLoginBody": func(
			t *testing.T, f *fixture, a *webauthntest.Authenticator, opts ...webauthn.FinishOption,
		) (*webauthn.Credential, error) {
			t.Helper()

			assertion, err := f.rp.BeginLogin(t.Context(), f.user)
			must.NoError(t, err)

			return f.rp.FinishLoginBody(t.Context(), f.user,
				bytes.NewReader(a.Assert(t, assertion.Response.Challenge.String(), f.user.handle)), opts...)
		},
		"FinishDiscoverableLogin": func(
			t *testing.T, f *fixture, a *webauthntest.Authenticator, opts ...webauthn.FinishOption,
		) (*webauthn.Credential, error) {
			t.Helper()

			assertion, err := f.rp.BeginDiscoverableLogin(t.Context())
			must.NoError(t, err)

			found, credential, err := f.rp.FinishDiscoverableLogin(t.Context(), handlerFor(f.user),
				post(t, a.Assert(t, assertion.Response.Challenge.String(), f.user.handle)), opts...)
			test.EqOp(t, err == nil, found != nil)

			return credential, err
		},
		"FinishDiscoverableLoginBody": func(
			t *testing.T, f *fixture, a *webauthntest.Authenticator, opts ...webauthn.FinishOption,
		) (*webauthn.Credential, error) {
			t.Helper()

			assertion, err := f.rp.BeginDiscoverableLogin(t.Context())
			must.NoError(t, err)

			found, credential, err := f.rp.FinishDiscoverableLoginBody(t.Context(), handlerFor(f.user),
				bytes.NewReader(a.Assert(t, assertion.Response.Challenge.String(), f.user.handle)), opts...)
			test.EqOp(t, err == nil, found != nil)

			return credential, err
		},
	}

	T.Run("a step-up login cannot be answered with a plain login's challenge", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		f := newFixture(t)
		pinned := f.verified.CredentialID()

		_, err := f.rp.BeginLogin(ctx, f.user,
			gowebauthn.WithUserVerification(protocol.VerificationRequired),
			gowebauthn.WithAllowedCredentials([]protocol.CredentialDescriptor{{
				Type:         protocol.PublicKeyCredentialType,
				CredentialID: pinned,
			}}))
		must.NoError(t, err)

		plain, err := f.rp.BeginLogin(ctx, f.user)
		must.NoError(t, err)

		credential, err := f.rp.FinishLogin(ctx, f.user,
			post(t, f.unverified.Assert(t, plain.Response.Challenge.String(), f.user.handle)),
			webauthn.RequireUserVerification(), webauthn.RequireCredential(pinned))
		test.ErrorIs(t, err, webauthn.ErrUserVerificationRequired)
		test.Nil(t, credential)
	})

	for name, finish := range finishes {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			t.Run("requires nothing it was not told to", func(t *testing.T) {
				t.Parallel()

				f := newFixture(t)

				credential, err := finish(t, f, f.unverified, nil)
				must.NoError(t, err)
				test.False(t, credential.Flags.UserVerified)
			})

			t.Run("refuses an unverified user", func(t *testing.T) {
				t.Parallel()

				f := newFixture(t)

				credential, err := finish(t, f, f.unverified, webauthn.RequireUserVerification())
				test.ErrorIs(t, err, webauthn.ErrUserVerificationRequired)
				test.Nil(t, credential)
			})

			t.Run("refuses another credential", func(t *testing.T) {
				t.Parallel()

				f := newFixture(t)

				credential, err := finish(t, f, f.unverified, webauthn.RequireCredential(f.verified.CredentialID()))
				test.ErrorIs(t, err, webauthn.ErrCredentialNotAllowed)
				test.Nil(t, credential)
			})

			t.Run("accepts an assertion that meets every requirement", func(t *testing.T) {
				t.Parallel()

				f := newFixture(t)

				credential, err := finish(t, f, f.verified,
					webauthn.RequireUserVerification(),
					webauthn.RequireCredential(f.unverified.CredentialID(), f.verified.CredentialID()))
				must.NoError(t, err)
				test.Eq(t, f.verified.CredentialID(), credential.ID)
			})
		})
	}

	// An allow-list that came back empty is not the absence of one.
	T.Run("naming no credential refuses them all", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)

		_, err := finishes["FinishLogin"](t, f, f.verified, webauthn.RequireCredential())
		test.ErrorIs(t, err, webauthn.ErrCredentialNotAllowed)
	})
}
