package webauthn

import (
	"bytes"
)

// FinishOption states what a finish call requires of the assertion it accepts.
//
// It is the finish-side counterpart of the options a Begin takes, and the only
// one of the two that is a guarantee: the client chooses which outstanding
// challenge it answers, so what one Begin asked for says nothing about the
// assertion that arrives.
//
// Requirements accumulate. An assertion has to meet every one it is given, and
// the first unmet one, in the order the options were passed, is what is
// reported.
type FinishOption func(*finishOptions)

type finishOptions struct {
	requirements []func(*Credential) error
}

// check holds a validated credential to every requirement in opts, ignoring nil
// entries.
func check(credential *Credential, opts []FinishOption) error {
	o := &finishOptions{}

	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	for _, requirement := range o.requirements {
		if err := requirement(credential); err != nil {
			return err
		}
	}

	return nil
}

// RequireUserVerification refuses an assertion that did not verify the user,
// whatever the answered ceremony asked for. The refusal is
// ErrUserVerificationRequired.
func RequireUserVerification() FinishOption {
	return func(o *finishOptions) {
		o.requirements = append(o.requirements, func(credential *Credential) error {
			if !credential.Flags.UserVerified {
				return ErrUserVerificationRequired
			}

			return nil
		})
	}
}

// RequireCredential refuses an assertion made with any credential but the ones
// named, whatever the answered ceremony allowed. The refusal is
// ErrCredentialNotAllowed.
//
// Naming none refuses every assertion: a caller whose list of acceptable
// credentials came back empty has nothing it accepts, not no preference.
func RequireCredential(ids ...[]byte) FinishOption {
	return func(o *finishOptions) {
		o.requirements = append(o.requirements, func(credential *Credential) error {
			for _, id := range ids {
				if bytes.Equal(id, credential.ID) {
					return nil
				}
			}

			return ErrCredentialNotAllowed
		})
	}
}
