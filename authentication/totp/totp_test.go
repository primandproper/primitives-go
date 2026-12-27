package totp_test

import (
	"testing"
	"time"

	authtotp "github.com/primandproper/primitives-go/v3/authentication/totp"
	clockmock "github.com/primandproper/primitives-go/v3/clock/mock"

	"github.com/pquerna/otp/totp"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

const (
	exampleSecret = "HEREISASECRETWHICHIVEMADEUPBECAUSEIWANNATESTRELIABLY"

	// exampleStep is the step the pinned verifiers' clocks sit in.
	exampleStep authtotp.Step = 58_907_520
)

// stepStart returns the instant step begins.
func stepStart(step authtotp.Step) time.Time {
	return time.Unix(int64(step)*30, 0).UTC()
}

// codeFor generates exampleSecret's code for step.
func codeFor(t *testing.T, step authtotp.Step) string {
	t.Helper()

	code, err := totp.GenerateCode(exampleSecret, stepStart(step))
	must.NoError(t, err)

	return code
}

// verifierAt returns a verifier whose clock is stopped at now.
func verifierAt(now time.Time) *authtotp.CodeVerifier {
	return authtotp.NewVerifier(authtotp.WithClock(&clockmock.ClockMock{
		NowFunc: func() time.Time { return now },
	}))
}

func TestNewVerifier(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		v := authtotp.NewVerifier()
		must.NotNil(t, v)
	})
}

func TestVerifier_Verify(T *testing.T) {
	T.Parallel()

	T.Run("defaults to the wall clock", func(t *testing.T) {
		t.Parallel()

		now := time.Now()
		code, err := totp.GenerateCode(exampleSecret, now)
		must.NoError(t, err)

		step, err := authtotp.NewVerifier().Verify(t.Context(), exampleSecret, code)
		must.NoError(t, err)
		test.EqOp(t, authtotp.Step(now.Unix()/30), step)
	})

	// The first and last instants of a step have to agree on what it accepts.
	for name, now := range map[string]time.Time{
		"at the start of a step": stepStart(exampleStep),
		"at the end of a step":   stepStart(exampleStep + 1).Add(-time.Nanosecond),
	} {
		T.Run("returns the matching step "+name, func(t *testing.T) {
			t.Parallel()

			for _, want := range []authtotp.Step{exampleStep - 1, exampleStep, exampleStep + 1} {
				step, err := verifierAt(now).Verify(t.Context(), exampleSecret, codeFor(t, want))
				must.NoError(t, err)
				test.EqOp(t, want, step)
			}
		})

		T.Run("refuses codes two steps away "+name, func(t *testing.T) {
			t.Parallel()

			for _, other := range []authtotp.Step{exampleStep - 2, exampleStep + 2} {
				step, err := verifierAt(now).Verify(t.Context(), exampleSecret, codeFor(t, other))
				test.ErrorIs(t, err, authtotp.ErrInvalidCode)
				test.EqOp(t, 0, step)
			}
		})
	}

	T.Run("the epoch has no previous step", func(t *testing.T) {
		t.Parallel()

		step, err := verifierAt(stepStart(0)).Verify(t.Context(), exampleSecret, codeFor(t, 1))
		must.NoError(t, err)
		test.EqOp(t, 1, step)
	})

	T.Run("empty code returns ErrCodeRequired", func(t *testing.T) {
		t.Parallel()

		step, err := authtotp.NewVerifier().Verify(t.Context(), exampleSecret, "")
		test.ErrorIs(t, err, authtotp.ErrCodeRequired)
		test.EqOp(t, 0, step)
	})

	for name, tc := range map[string]struct{ secret, code string }{
		"wrong code":                {secret: exampleSecret, code: "000000"},
		"code of the wrong size":    {secret: exampleSecret, code: "12345"},
		"secret that is not base32": {secret: "not base32!", code: "123456"},
	} {
		T.Run(name+" returns ErrInvalidCode", func(t *testing.T) {
			t.Parallel()

			step, err := verifierAt(stepStart(exampleStep)).Verify(t.Context(), tc.secret, tc.code)
			test.ErrorIs(t, err, authtotp.ErrInvalidCode)
			test.EqOp(t, 0, step)
		})
	}
}

func TestCheckNotReplayed(T *testing.T) {
	T.Parallel()

	T.Run("a newer step is accepted", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, authtotp.CheckNotReplayed(5, 4))
	})

	T.Run("the same step is refused", func(t *testing.T) {
		t.Parallel()

		test.ErrorIs(t, authtotp.CheckNotReplayed(5, 5), authtotp.ErrCodeAlreadyUsed)
	})

	T.Run("an older step is refused", func(t *testing.T) {
		t.Parallel()

		test.ErrorIs(t, authtotp.CheckNotReplayed(4, 5), authtotp.ErrCodeAlreadyUsed)
	})

	T.Run("tracking the last step makes a code single-use", func(t *testing.T) {
		t.Parallel()

		var lastAccepted authtotp.Step

		signIn := func(now time.Time, code string) error {
			step, err := verifierAt(now).Verify(t.Context(), exampleSecret, code)
			if err != nil {
				return err
			}

			if err = authtotp.CheckNotReplayed(step, lastAccepted); err != nil {
				return err
			}

			lastAccepted = step

			return nil
		}

		code := codeFor(t, exampleStep)

		test.NoError(t, signIn(stepStart(exampleStep), code))
		test.ErrorIs(t, signIn(stepStart(exampleStep), code), authtotp.ErrCodeAlreadyUsed)

		// Still inside the skew window one step later, and still refused.
		test.ErrorIs(t, signIn(stepStart(exampleStep+1), code), authtotp.ErrCodeAlreadyUsed)
		test.NoError(t, signIn(stepStart(exampleStep+1), codeFor(t, exampleStep+1)))
	})
}
