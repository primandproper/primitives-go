package webauthn_test

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/webauthn"
	"github.com/primandproper/primitives-go/v3/authentication/webauthn/webauthntest"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/logging/slog"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const cloneCounterName = "webauthn_clone_warnings"

// cloneTelemetry is everything a suspected clone is supposed to leave behind.
type cloneTelemetry struct {
	metrics.Provider

	spans   *tracetest.SpanRecorder
	failErr error
	logs    bytes.Buffer
	total   int64
}

// cloneCounter adds to its telemetry's total.
type cloneCounter struct{ telemetry *cloneTelemetry }

func (c *cloneCounter) Add(_ context.Context, incr int64, _ ...metric.AddOption) {
	c.telemetry.total += incr
}

func newCloneTelemetry() *cloneTelemetry {
	return &cloneTelemetry{Provider: metricsnoop.NewMetricsProvider(), spans: tracetest.NewSpanRecorder()}
}

func (c *cloneTelemetry) NewInt64Counter(name string, opts ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
	if name != cloneCounterName {
		return c.Provider.NewInt64Counter(name, opts...)
	}

	if c.failErr != nil {
		return nil, c.failErr
	}

	return &cloneCounter{telemetry: c}, nil
}

func (c *cloneTelemetry) options(tb testing.TB, opts ...webauthn.Option) []webauthn.Option {
	tb.Helper()

	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(c.spans))

	return append([]webauthn.Option{
		webauthn.WithLogger(slog.NewSlogLogger(logging.DebugLevel, slog.WithWriter(&c.logs))),
		webauthn.WithTracerProvider(tracerProvider),
		webauthn.WithMetricsProvider(c),
	}, opts...)
}

// expect asserts that exactly n clone warnings were counted, logged and traced.
func (c *cloneTelemetry) expect(tb testing.TB, n int) {
	tb.Helper()

	test.EqOp(tb, int64(n), c.total)
	test.EqOp(tb, n, strings.Count(c.logs.String(), `"level":"WARN"`), test.Sprint(c.logs.String()))

	marked := 0

	for _, span := range c.spans.Ended() {
		if slices.Contains(span.Attributes(), attribute.Bool("webauthn.clone_warning", true)) {
			marked++
		}
	}

	test.EqOp(tb, n, marked)
}

// loginFunc runs one whole login ceremony.
type loginFunc func(
	*testing.T, *webauthn.RelyingParty, *testUser, *webauthntest.Authenticator, ...webauthn.FinishOption,
) (*webauthn.Credential, error)

func namedLogin(
	t *testing.T,
	rp *webauthn.RelyingParty,
	user *testUser,
	authenticator *webauthntest.Authenticator,
	opts ...webauthn.FinishOption,
) (*webauthn.Credential, error) {
	t.Helper()

	assertion, err := rp.BeginLogin(t.Context(), user)
	must.NoError(t, err)

	return rp.FinishLogin(t.Context(), user,
		post(t, authenticator.Assert(t, assertion.Response.Challenge.String(), user.handle)), opts...)
}

func discoverableLogin(
	t *testing.T,
	rp *webauthn.RelyingParty,
	user *testUser,
	authenticator *webauthntest.Authenticator,
	opts ...webauthn.FinishOption,
) (*webauthn.Credential, error) {
	t.Helper()

	assertion, err := rp.BeginDiscoverableLogin(t.Context())
	must.NoError(t, err)

	found, credential, err := rp.FinishDiscoverableLogin(t.Context(), handlerFor(user),
		post(t, authenticator.Assert(t, assertion.Response.Challenge.String(), user.handle)), opts...)
	if err != nil {
		test.Nil(t, found)

		return credential, err
	}

	// The application's own user, not whatever the relying party verified
	// against.
	same, ok := found.(*testUser)
	must.True(t, ok)
	test.True(t, same == user)

	return credential, nil
}

// storedPasskey is a user who already has authenticator's passkey.
func storedPasskey(tb testing.TB, authenticator *webauthntest.Authenticator) *testUser {
	tb.Helper()

	user := newTestUser("user-one")
	stored := authenticator.Credential(tb)
	user.add(&stored)

	return user
}

func TestRelyingParty_cloneWarning(T *testing.T) {
	T.Parallel()

	for name, login := range map[string]loginFunc{"named": namedLogin, "discoverable": discoverableLogin} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			// cloned is a user whose original device has logged in twice since
			// the copy was made, so the copy's next counter is a lower one.
			cloned := func(t *testing.T, rp *webauthn.RelyingParty) (user *testUser, original, clone *webauthntest.Authenticator) {
				t.Helper()

				original = webauthntest.NewAuthenticator(t, testRPID, testOrigin)
				user = storedPasskey(t, original)
				clone = original.Clone()

				for range 2 {
					credential, err := login(t, rp, user, original)
					must.NoError(t, err)
					must.False(t, credential.Authenticator.CloneWarning)

					user.credentials = []webauthn.Credential{*credential}
				}

				return user, original, clone
			}

			t.Run("records a lower counter and lets it in by default", func(t *testing.T) {
				t.Parallel()

				telemetry := newCloneTelemetry()
				rp := newTestRelyingParty(t, newMemoryStore(), telemetry.options(t)...)
				user, _, clone := cloned(t, rp)
				telemetry.expect(t, 0)

				credential, err := login(t, rp, user, clone)
				must.NoError(t, err)
				test.True(t, credential.Authenticator.CloneWarning)
				test.EqOp(t, user.credentials[0].Authenticator.SignCount, credential.Authenticator.SignCount)
				telemetry.expect(t, 1)
			})

			t.Run("refuses a lower counter when told to, and still records it", func(t *testing.T) {
				t.Parallel()

				telemetry := newCloneTelemetry()
				rp := newTestRelyingParty(t, newMemoryStore(), telemetry.options(t, webauthn.WithCloneRejection())...)
				user, original, clone := cloned(t, rp)

				credential, err := login(t, rp, user, clone)
				test.ErrorIs(t, err, webauthn.ErrClonedAuthenticator)
				test.Nil(t, credential)
				telemetry.expect(t, 1)

				// The original, whose counter does advance, is not locked out.
				_, err = login(t, rp, user, original)
				test.NoError(t, err)
				telemetry.expect(t, 1)
			})

			// The library never clears the flag, so an application that stores
			// the whole credential hands it back on every later login. Those
			// logins are ordinary ones.
			t.Run("does not repeat a warning that was stored", func(t *testing.T) {
				t.Parallel()

				telemetry := newCloneTelemetry()
				rp := newTestRelyingParty(t, newMemoryStore(), telemetry.options(t, webauthn.WithCloneRejection())...)
				authenticator := webauthntest.NewAuthenticator(t, testRPID, testOrigin)
				user := storedPasskey(t, authenticator)
				user.credentials[0].Authenticator.CloneWarning = true

				credential, err := login(t, rp, user, authenticator)
				must.NoError(t, err)
				test.True(t, credential.Authenticator.CloneWarning)
				test.EqOp(t, authenticator.SignCount(), credential.Authenticator.SignCount)
				telemetry.expect(t, 0)
			})

			t.Run("records a clone the finish options refuse", func(t *testing.T) {
				t.Parallel()

				telemetry := newCloneTelemetry()
				rp := newTestRelyingParty(t, newMemoryStore(), telemetry.options(t)...)
				user, _, clone := cloned(t, rp)

				_, err := login(t, rp, user, clone, webauthn.RequireCredential())
				test.ErrorIs(t, err, webauthn.ErrCredentialNotAllowed)
				telemetry.expect(t, 1)
			})

			for optionName, opts := range map[string][]webauthn.Option{
				"without rejection": nil,
				"with rejection":    {webauthn.WithCloneRejection()},
			} {
				t.Run("accepts a counter that is always zero "+optionName, func(t *testing.T) {
					t.Parallel()

					telemetry := newCloneTelemetry()
					rp := newTestRelyingParty(t, newMemoryStore(), telemetry.options(t, opts...)...)
					authenticator := webauthntest.NewAuthenticator(t, testRPID, testOrigin, webauthntest.WithoutSignCount())
					user := storedPasskey(t, authenticator)

					for range 2 {
						credential, err := login(t, rp, user, authenticator)
						must.NoError(t, err)
						test.False(t, credential.Authenticator.CloneWarning)
						test.EqOp(t, uint32(0), credential.Authenticator.SignCount)

						user.credentials = []webauthn.Credential{*credential}
					}

					telemetry.expect(t, 0)
				})
			}
		})
	}

	T.Run("reports a provider that cannot build the counter", func(t *testing.T) {
		t.Parallel()

		telemetry := newCloneTelemetry()
		telemetry.failErr = platformerrors.New("meter unavailable")

		rp, err := webauthn.NewRelyingParty(t.Context(), &webauthn.Config{
			RPID:          testRPID,
			RPDisplayName: "Example",
			RPOrigins:     []string{testOrigin},
		}, newMemoryStore(), telemetry.options(t)...)
		test.ErrorIs(t, err, telemetry.failErr)
		test.Nil(t, rp)
	})

	// A handler that finds nobody is the library's to report, not a user to
	// verify against.
	T.Run("passes an empty lookup through", func(t *testing.T) {
		t.Parallel()

		rp := newTestRelyingParty(t, newMemoryStore())
		authenticator := webauthntest.NewAuthenticator(t, testRPID, testOrigin)

		assertion, err := rp.BeginDiscoverableLogin(t.Context())
		must.NoError(t, err)

		_, _, err = rp.FinishDiscoverableLogin(t.Context(),
			func(_, _ []byte) (webauthn.User, error) { return nil, nil },
			post(t, authenticator.Assert(t, assertion.Response.Challenge.String(), []byte("user-one"))))
		test.Error(t, err)
	})
}
