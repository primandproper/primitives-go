package totp

import (
	"testing"
	"time"

	clockmock "github.com/primandproper/primitives-go/v3/clock/mock"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/pquerna/otp/totp"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

const exampleInternalSecret = "HEREISASECRETWHICHIVEMADEUPBECAUSEIWANNATESTRELIABLY"

// exampleTime is pinned so that "000000" is known not to be a valid code.
var exampleTime = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// newRecordingVerifier builds a verifier with a RecordingObserver swapped in, so a
// test can drive Verify at exampleTime and assert that it opened and closed an operation.
func newRecordingVerifier(t *testing.T) (*CodeVerifier, *observability.RecordingObserver) {
	t.Helper()

	obs := observability.NewRecordingObserver()

	v := NewVerifier(WithClock(&clockmock.ClockMock{NowFunc: func() time.Time { return exampleTime }}))
	v.o11y = obs

	return v, obs
}

func TestVerifier_Verify_observability(T *testing.T) {
	T.Parallel()

	T.Run("valid code opens and ends an operation", func(t *testing.T) {
		t.Parallel()

		v, obs := newRecordingVerifier(t)

		code, err := totp.GenerateCode(exampleInternalSecret, exampleTime)
		must.NoError(t, err)

		_, err = v.Verify(t.Context(), exampleInternalSecret, code)
		test.NoError(t, err)

		must.SliceLen(t, 1, obs.Operations)
		must.True(t, obs.Operations[0].Ended)
		must.SliceEmpty(t, obs.Operations[0].Errors)
		test.MapEmpty(t, obs.Operations[0].Values)
	})

	T.Run("empty code still ends the operation", func(t *testing.T) {
		t.Parallel()

		v, obs := newRecordingVerifier(t)

		_, err := v.Verify(t.Context(), exampleInternalSecret, "")
		test.ErrorIs(t, err, ErrCodeRequired)

		must.SliceLen(t, 1, obs.Operations)
		must.True(t, obs.Operations[0].Ended)
	})

	T.Run("invalid code still ends the operation", func(t *testing.T) {
		t.Parallel()

		v, obs := newRecordingVerifier(t)

		_, err := v.Verify(t.Context(), exampleInternalSecret, "000000")
		test.ErrorIs(t, err, ErrInvalidCode)

		must.SliceLen(t, 1, obs.Operations)
		must.True(t, obs.Operations[0].Ended)
	})
}

func TestCodeVerifier_RecordsFailures(T *testing.T) {
	T.Parallel()

	// A failed second factor is the interesting half of this package, so it has
	// to reach the pillars rather than only the caller.
	for _, tc := range []struct {
		sentinel error
		name     string
		code     string
	}{
		{name: "an absent code", code: "", sentinel: ErrCodeRequired},
		{name: "a code that does not validate", code: "000000", sentinel: ErrInvalidCode},
	} {
		T.Run(tc.name+" is recorded", func(t *testing.T) {
			t.Parallel()

			v, obs := newRecordingVerifier(t)

			_, err := v.Verify(t.Context(), exampleInternalSecret, tc.code)
			test.ErrorIs(t, err, tc.sentinel)

			must.SliceLen(t, 1, obs.Operations)
			must.SliceLen(t, 1, obs.Operations[0].Errors)
			test.ErrorIs(t, obs.Operations[0].Errors[0], tc.sentinel)

			// Neither the code nor the secret may reach telemetry.
			test.MapEmpty(t, obs.Operations[0].Values)
		})
	}
}
