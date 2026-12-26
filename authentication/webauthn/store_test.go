package webauthn

import (
	stderrors "errors"
	"testing"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
)

// validSession is a session ValidateSession has nothing to say about, for a case
// to break one field of.
func validSession() *SessionData {
	return &SessionData{
		Challenge: "chal", Expires: time.Now().Add(time.Minute),
		Ceremony: CeremonyLogin,
	}
}

func TestValidateSession(T *testing.T) {
	T.Parallel()

	T.Run("accepts every kind of ceremony", func(t *testing.T) {
		t.Parallel()

		for _, ceremony := range []Ceremony{CeremonyRegistration, CeremonyLogin, CeremonyDiscoverableLogin} {
			session := validSession()
			session.Ceremony = ceremony

			test.NoError(t, ValidateSession(session, time.Minute), test.Sprintf("ceremony %q", ceremony))
		}
	})

	T.Run("refuses a nil ceremony", func(t *testing.T) {
		t.Parallel()

		err := ValidateSession(nil, time.Minute)
		test.ErrorIs(t, err, ErrNilSession)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})

	// The challenge is the ceremony's identity. Stored under nothing, it would
	// be handed to the next lookup that also had nothing.
	T.Run("refuses a ceremony with no challenge", func(t *testing.T) {
		t.Parallel()

		err := ValidateSession(&SessionData{}, time.Minute)
		test.ErrorIs(t, err, ErrChallengeRequired)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
	})

	T.Run("refuses a ceremony of no known kind", func(t *testing.T) {
		t.Parallel()

		for _, ceremony := range []Ceremony{"", "step_up"} {
			session := validSession()
			session.Ceremony = ceremony

			test.ErrorIs(t, ValidateSession(session, time.Minute), ErrUnknownCeremony,
				test.Sprintf("ceremony %q", ceremony))
		}
	})

	// The library reads a zero deadline as no deadline at all.
	T.Run("refuses a ceremony with no deadline", func(t *testing.T) {
		t.Parallel()

		session := validSession()
		session.Expires = time.Time{}

		err := ValidateSession(session, time.Minute)
		test.ErrorIs(t, err, ErrDeadlineRequired)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
	})

	// Zero is refused rather than read as "no expiry", which is the reading
	// every cache gives it: ceremony state that never expires is a challenge
	// that can be answered next year.
	T.Run("refuses a TTL that is not positive", func(t *testing.T) {
		t.Parallel()

		for _, ttl := range []time.Duration{0, -time.Nanosecond, -time.Hour} {
			test.ErrorIs(t, ValidateSession(validSession(), ttl), ErrNonPositiveTTL,
				test.Sprintf("ttl %v", ttl))
		}
	})

	// The order matters for the answer a caller gets: a nil session has no
	// challenge to complain about, so complaining about the challenge would
	// send them looking at the wrong argument.
	T.Run("reports the first thing that is wrong", func(t *testing.T) {
		t.Parallel()

		test.ErrorIs(t, ValidateSession(nil, 0), ErrNilSession)
		test.ErrorIs(t, ValidateSession(&SessionData{}, 0), ErrChallengeRequired)
	})
}

func TestSentinels(T *testing.T) {
	T.Parallel()

	// The chain a caller checks against. Every unusable challenge reads as
	// ErrSessionNotFound, whether the store could tell why or not, so a caller
	// that does not care writes one check.
	T.Run("an expired ceremony reads as an absent one", func(t *testing.T) {
		t.Parallel()

		test.True(t, stderrors.Is(ErrSessionExpired, ErrSessionNotFound))
		test.False(t, stderrors.Is(ErrSessionNotFound, ErrSessionExpired))
	})

	T.Run("the argument sentinels wrap the platform's own", func(t *testing.T) {
		t.Parallel()

		for name, err := range map[string]error{
			"nil session":  ErrNilSession,
			"nil store":    ErrNilStore,
			"nil user":     ErrNilUser,
			"nil handler":  ErrNilHandler,
			"nil response": ErrNilResponse,
		} {
			test.ErrorIs(t, err, platformerrors.ErrNilInputParameter, test.Sprintf("sentinel %q", name))
		}

		test.ErrorIs(t, ErrChallengeRequired, platformerrors.ErrEmptyInputParameter)
	})
}
