/*
Package webauthn provides passkey registration and login over
github.com/go-webauthn/webauthn, and the ceremony store that makes it work on
more than one replica.

# The ceremony is stateful, and that state is the hard part

A WebAuthn ceremony spans two round trips. The server issues a challenge, the
authenticator signs it, and the server verifies the signature against the
challenge it issued — which means the challenge, and the rest of the
[SessionData] beside it, has to still be there when the second request arrives.
The reference examples for every Go WebAuthn library keep that in a map or in a
cookie-backed session, and both are wrong the moment there is a second replica:
the challenge is issued by one instance and verified by another, and the login
fails intermittently in a way that looks like a client bug.

[SessionStore] is that state, behind an interface with two implementations. This
module ships authentication/webauthn/cache, which is a cache.Cache. The other is
a SQL table, and because nothing here owns a table it lives in platform-go
(github.com/primandproper/platform-go), as authentication/webauthnsessions. Both
survive a second replica as long as what backs them does; a memory cache does
not, and its doc says so.

# The user is yours

This package names no user type. [User] is go-webauthn's own interface — a
handle, a name, a display name, and the credentials — and adapting an
application's user to it is twenty lines the application writes, because only
the application knows where its credentials are stored. What is here is the
protocol half: the ceremonies, their state, and the deadline that bounds them.

Storing credentials is likewise the application's: a [Credential] returned by
FinishRegistration is a value to persist, and the sign count on the one
returned by FinishLogin is a value to write back.

# A cloned authenticator is a warning unless you say otherwise

A signature counter that fails to advance past the stored one suggests the
credential's private key has been copied. By default such a login succeeds, with
Authenticator.CloneWarning set on the returned [Credential], a logged warning,
and a count on webauthn_clone_warnings. A caller either reads that flag and acts
on it or builds the relying party with [WithCloneRejection], which fails the
login with [ErrClonedAuthenticator].

# One deadline

Config.CeremonyTimeout is the only expiry knob, and it lands in three places
that would otherwise be three settings able to disagree: the timeout the
browser is asked to honor, the expiry the library enforces server-side when it
verifies, and the TTL the ceremony's state is stored under. A ceremony that has
run out of time therefore fails the same way wherever it is noticed.

# A challenge is used once

[SessionStore.Consume] fetches and removes in one operation, so an assertion
cannot be replayed inside the ceremony window by sending it twice. That is the
interface's whole reason for having Consume rather than a Get and a Delete: a
store that hands the same challenge to two callers is a store that has to be
remembered about, and this one cannot be forgotten.

# What a Begin asked for is not what a Finish got

The options passed to a Begin shape the challenge the client is offered. They
are not a guarantee about the assertion that comes back. A finish call finds its
ceremony by the challenge the client echoes, and the client may echo any
outstanding challenge it holds: a step-up endpoint that began its login with
user verification required, and one credential allowed, can be sent an answer to
a plain login begun a moment earlier that asked for neither.

Each session records its [Ceremony], so a challenge issued for one kind is
refused by the finish of another with [ErrCeremonyMismatch]. That does not tell
one login from another. An endpoint whose policy depends on user verification,
or on which credential answered, says so where it finishes, with the matching
[FinishOption]:

	credential, err := rp.FinishLogin(ctx, user, req,
		webauthn.RequireUserVerification(),
		webauthn.RequireCredential(pinned.ID))

These are checked against the assertion itself, so they hold whichever challenge
was answered. "Preferred" user verification in particular checks nothing: a
caller that did not require it reads Flags.UserVerified on the returned
[Credential] to learn whether it happened.

# Usage

	// c is a cache.Cache[webauthn.SessionData], backed by redis.
	store, err := webauthncache.NewSessionStore(c)
	// ...

	rp, err := webauthn.NewRelyingParty(ctx, &webauthn.Config{
		RPID:          "example.com",
		RPDisplayName: "Example",
		RPOrigins:     []string{"https://example.com"},
	}, store)
	// ...

	// Registration, first request.
	creation, err := rp.BeginRegistration(ctx, user)
	// ... write creation to the response.

	// Registration, second request.
	credential, err := rp.FinishRegistration(ctx, user, req)
	// ... store credential against the user.

authentication/webauthn/config assembles all of that from environment
configuration, and registers it with a do.Injector — over a cache. Choosing
between a cache and the SQL table above is done in platform-go, by
authentication/webauthnsessions/config, and that package's doc.go says why.
*/
package webauthn
