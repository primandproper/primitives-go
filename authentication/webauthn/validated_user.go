package webauthn

import (
	"bytes"

	"github.com/go-webauthn/webauthn/protocol"
)

// validatedUser is the user a login is verified against, keeping hold of the
// credentials the library read from it.
//
// The credential the library hands back cannot say on its own whether this
// login raised its CloneWarning: the library sets the flag and never clears it,
// so one an application stored comes back set on every login after. Telling the
// two apart takes the credential as it was before, and reading it a second time
// could return a count another login has since written.
type validatedUser struct {
	User

	stored []Credential
}

// WebAuthnCredentials returns the user's credentials, remembering them.
func (u *validatedUser) WebAuthnCredentials() []Credential {
	u.stored = u.User.WebAuthnCredentials()

	return u.stored
}

// resolveWith wraps handler so that the user it resolves becomes the one u
// stands in for. A failed or empty lookup is passed through for the library to
// report.
func (u *validatedUser) resolveWith(handler DiscoverableUserHandler) DiscoverableUserHandler {
	return func(rawID, userHandle []byte) (User, error) {
		user, err := handler(rawID, userHandle)
		if err != nil || user == nil {
			return nil, err
		}

		u.User = user

		return u, nil
	}
}

// cloneSuspected reports whether the counter in a verified assertion failed to
// advance past the stored one. The rule is the library's own, applied to the
// stored authenticator with any earlier warning cleared.
func (u *validatedUser) cloneSuspected(parsed *protocol.ParsedCredentialAssertionData) bool {
	for i := range u.stored {
		if !bytes.Equal(u.stored[i].ID, parsed.RawID) {
			continue
		}

		authenticator := u.stored[i].Authenticator
		authenticator.CloneWarning = false
		authenticator.UpdateCounter(parsed.Response.AuthenticatorData.Counter)

		return authenticator.CloneWarning
	}

	return false
}
