// Package totp provides a TOTP (RFC 6238) second-factor verifier. It is
// intentionally decoupled from authentication.Authenticator so that password
// verification and second-factor verification can evolve independently.
//
// # Replay
//
// A valid code is not enough. To tolerate clock skew a verifier accepts the
// current 30-second step and one on either side, so a code stays valid for up to
// ninety seconds, and anyone who observes it in that window — over a shoulder,
// through a phishing proxy, in a log — can present it again. RFC 6238 section
// 5.2 says a verifier must not accept a second attempt for the same step.
//
// Refusing one takes state, and this package keeps none. What it reports is the
// [Step] a code matched. Store the last accepted step per secret, and refuse any
// step that is not newer:
//
//	step, err := verifier.Verify(ctx, user.TOTPSecret, code)
//	if err != nil {
//		return err
//	}
//
//	if err = totp.CheckNotReplayed(step, user.LastTOTPStep); err != nil {
//		return err
//	}
//
//	user.LastTOTPStep = step // written in the sign-in's transaction
//
// The last accepted step belongs in the same row as the secret, and is updated in
// the same transaction as the sign-in. Read the row under a lock, or make the
// update conditional on the stored step still being the older one: two requests
// that both read the old step before either writes would both be accepted.
// Zero is the right starting value for a secret no code has been accepted for.
package totp

import (
	"context"

	"github.com/primandproper/primitives-go/v3/clock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/hotp"
)

const (
	serviceName = "totp"

	// periodSeconds is the length of one Step.
	periodSeconds = 30
)

var (
	// ErrInvalidCode indicates the provided TOTP code did not validate against the secret.
	ErrInvalidCode = platformerrors.New("invalid TOTP code")
	// ErrCodeRequired indicates TOTP is enabled but no code was provided.
	ErrCodeRequired = platformerrors.New("TOTP code required but not provided")
	// ErrCodeAlreadyUsed indicates the code was valid but its step is not newer
	// than the last one accepted for this secret.
	ErrCodeAlreadyUsed = platformerrors.New("TOTP code already used")
)

// Step is a TOTP time step: the count of 30-second periods since the Unix
// epoch. Steps increase monotonically, which is what makes "has this code been
// used" a single integer comparison.
type Step uint64

// CheckNotReplayed returns ErrCodeAlreadyUsed unless matched is strictly greater
// than lastAccepted. The package documentation's Replay section shows where it
// goes in a sign-in.
func CheckNotReplayed(matched, lastAccepted Step) error {
	if matched <= lastAccepted {
		return ErrCodeAlreadyUsed
	}

	return nil
}

// Verifier verifies a TOTP code against a shared secret.
type Verifier interface {
	// Verify returns the step code is valid for. A caller that stores the last
	// accepted step per secret, and refuses any step that is not greater, has
	// made each code single-use; CheckNotReplayed is that comparison.
	//
	// It returns a zero Step with ErrCodeRequired if code is empty, and with
	// ErrInvalidCode if the code does not validate.
	Verify(ctx context.Context, secret, code string) (Step, error)
}

var _ Verifier = (*CodeVerifier)(nil)

// CodeVerifier is the github.com/pquerna/otp-backed Verifier. It is exported,
// and returned by NewVerifier, so a caller can depend on the verifier it built
// rather than on the Verifier seam.
type CodeVerifier struct {
	o11y  observability.Observer
	clock clock.Clock
}

// NewVerifier returns a Verifier backed by github.com/pquerna/otp.
func NewVerifier(opts ...Option) *CodeVerifier {
	o := newOptions(opts)

	return &CodeVerifier{
		o11y:  observability.NewObserver(serviceName, o.logger, o.tracerProvider),
		clock: o.clock,
	}
}

// Verify implements Verifier.
//
// A rejection is recorded on the span and logged, because a second factor that
// fails is the interesting half of this package: a password that worked
// followed by a code that did not is what a stuffing run looks like from the
// inside, and the sentinel alone leaves that to whoever remembered to log it.
//
// Neither the code nor the secret reaches telemetry. What is recorded is that a
// verification failed and why, which is what a deployment can alert on without
// putting a live second factor in a log aggregator.
func (v *CodeVerifier) Verify(ctx context.Context, secret, code string) (Step, error) {
	_, op := v.o11y.Begin(ctx)
	defer op.End()

	if code == "" {
		return 0, op.Error(ErrCodeRequired, "verifying TOTP code")
	}

	step, ok := matchStep(v.clock.Now().Unix()/periodSeconds, secret, code)
	if !ok {
		return 0, op.Error(ErrInvalidCode, "verifying TOTP code")
	}

	return step, nil
}

// matchStep reports which of the current step and its two neighbors code is valid
// for. It checks all three even after a match, so that timing does not reveal
// which one matched.
func matchStep(current int64, secret, code string) (matched Step, ok bool) {
	// What authenticator apps expect, and what enrolled secrets were issued under.
	// Digits has to be spelled out: hotp defaults it when generating a code but
	// not when validating one, where zero fails every code on its length.
	opts := hotp.ValidateOpts{Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1}

	for _, candidate := range [...]int64{current, current - 1, current + 1} {
		if candidate < 0 {
			continue // before the epoch, where there are no steps
		}

		counter := uint64(candidate)

		// An error is a code of the wrong length or a secret that is not base32.
		// No code is valid in either case, so it reads as no match.
		valid, err := hotp.ValidateCustom(code, counter, secret, opts)
		if err == nil && valid && !ok {
			matched, ok = Step(counter), true
		}
	}

	return matched, ok
}
