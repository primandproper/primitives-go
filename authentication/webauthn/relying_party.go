package webauthn

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	"github.com/go-webauthn/webauthn/protocol"
	gowebauthn "github.com/go-webauthn/webauthn/webauthn"
)

// serviceName names the loggers, spans, and instruments this package emits.
const serviceName = "webauthn"

// challengeKey is the span and log key the ceremony's challenge is recorded
// under. The challenge is public — it travels to the browser and back in the
// clear — and it is the only handle that ties a Begin to its Finish in a log
// aggregator, which is what makes a failed ceremony diagnosable at all.
const challengeKey = "webauthn.challenge"

// cloneWarningKey is the span and log key set on a login whose signature
// counter suggests a cloned authenticator. The credential itself is not
// recorded; the challenge beside it is what ties the line to a ceremony.
const cloneWarningKey = "webauthn.clone_warning"

// RelyingParty runs the registration and login ceremonies for one Relying
// Party, keeping each ceremony's state in a SessionStore between the request
// that begins it and the request that finishes it.
//
// It is exported, and returned by NewRelyingParty, so a caller depends on what
// it built rather than on an interface. There is no interface: this is the
// protocol, and a second implementation of it would be a second WebAuthn.
type RelyingParty struct {
	webauthn *gowebauthn.WebAuthn
	store    SessionStore
	clock    clock.Clock
	o11y     observability.Observer

	instruments   *metrics.OperationSet
	cloneWarnings metrics.Int64Counter

	ceremonyTimeout time.Duration
	rejectClones    bool
}

// NewRelyingParty builds a RelyingParty over a session store.
//
// The store is required and has no default, for the reason ErrNilStore gives:
// the map every WebAuthn example starts from works until there are two
// replicas, and then fails a fraction of logins in a way that reads as a client
// bug.
//
// The context is for validating the config, which is done here rather than left
// to a composition root — an RPID that is not a domain, or an origin list that
// is empty, is a service that cannot register a passkey, and finding that out
// at the first registration is finding it out from a user.
func NewRelyingParty(ctx context.Context, cfg *Config, store SessionStore, opts ...Option) (*RelyingParty, error) {
	if cfg == nil {
		return nil, platformerrors.Wrap(platformerrors.ErrNilInputParameter, "nil webauthn config")
	}

	if store == nil {
		return nil, ErrNilStore
	}

	// Everything below reads the defaulted copy; the caller's config is theirs.
	resolved := cfg.WithDefaults()

	if err := resolved.ValidateWithContext(ctx); err != nil {
		return nil, platformerrors.Wrap(err, "validating webauthn config")
	}

	o := newOptions(opts)

	w, err := gowebauthn.New(resolved.protocolConfig())
	if err != nil {
		return nil, platformerrors.Wrap(err, "building webauthn relying party")
	}

	instruments, err := metrics.NewOperationSet(o.metricsProvider, serviceName)
	if err != nil {
		return nil, err
	}

	cloneWarnings, err := metrics.EnsureMetricsProvider(o.metricsProvider).NewInt64Counter(serviceName + "_clone_warnings")
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating webauthn clone warning counter")
	}

	return &RelyingParty{
		webauthn:        w,
		store:           store,
		clock:           o.clock,
		o11y:            observability.NewObserver(serviceName, o.logger, o.tracerProvider),
		instruments:     instruments,
		cloneWarnings:   cloneWarnings,
		rejectClones:    o.rejectClones,
		ceremonyTimeout: resolved.CeremonyTimeout.Duration(),
	}, nil
}

// BeginRegistration issues the credential creation options a browser needs to
// register a new passkey for user, and stores the ceremony's state.
//
// The state is not returned. It is stored under the challenge and read back by
// FinishRegistration from the challenge the client echoes, which is what lets
// the two requests land on different replicas — and what stops a caller from
// round-tripping the ceremony's state through the client, where it would be
// the client deciding what challenge it had been given.
//
// A deployment that wants usernameless (discoverable) login registers resident
// credentials, which is a per-ceremony option:
//
//	rp.BeginRegistration(ctx, user,
//		gowebauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired))
func (rp *RelyingParty) BeginRegistration(
	ctx context.Context,
	user User,
	opts ...RegistrationOption,
) (*protocol.CredentialCreation, error) {
	ctx, op := rp.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, rp.instruments.Latency)()

	rp.instruments.Attempt(ctx)

	if user == nil {
		return nil, rp.failed(ctx, op.Error(ErrNilUser, "beginning webauthn registration"))
	}

	creation, session, err := rp.webauthn.BeginRegistration(user, opts...)
	if err != nil {
		return nil, rp.failed(ctx, op.Error(err, "beginning webauthn registration"))
	}

	if err = rp.save(ctx, op, CeremonyRegistration, session); err != nil {
		return nil, err
	}

	return creation, nil
}

// FinishRegistration verifies an attestation response carried by an HTTP
// request and returns the credential to store against the user.
//
// The credential is returned rather than stored: where a passkey lives, and
// what else it is stored beside, is the application's. What this owes it is a
// credential that has been verified against a challenge this server issued,
// has not been answered before, and is still inside its ceremony window.
func (rp *RelyingParty) FinishRegistration(ctx context.Context, user User, r *http.Request) (*Credential, error) {
	ctx, op := rp.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, rp.instruments.Latency)()

	rp.instruments.Attempt(ctx)

	parsed, err := protocol.ParseCredentialCreationResponse(r)
	if err != nil {
		return nil, rp.failed(ctx, op.Error(err, "parsing webauthn attestation response"))
	}

	return rp.createCredential(ctx, op, user, parsed)
}

// FinishRegistrationBody is FinishRegistration for a caller that is not
// serving HTTP — a gRPC handler, a message consumer — and holds the
// attestation response as bytes:
//
//	rp.FinishRegistrationBody(ctx, user, bytes.NewReader(req.GetAttestationResponse()))
//
// It exists so that such a caller does not have to forge an *http.Request
// around its own payload to reach the verification.
func (rp *RelyingParty) FinishRegistrationBody(ctx context.Context, user User, body io.Reader) (*Credential, error) {
	ctx, op := rp.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, rp.instruments.Latency)()

	rp.instruments.Attempt(ctx)

	if body == nil {
		return nil, rp.failed(ctx, op.Error(ErrNilResponse, "parsing webauthn attestation response"))
	}

	parsed, err := protocol.ParseCredentialCreationResponseBody(body)
	if err != nil {
		return nil, rp.failed(ctx, op.Error(err, "parsing webauthn attestation response"))
	}

	return rp.createCredential(ctx, op, user, parsed)
}

// BeginLogin issues the assertion options for a known user, and stores the
// ceremony's state. Use BeginDiscoverableLogin when the user is not known yet.
func (rp *RelyingParty) BeginLogin(
	ctx context.Context,
	user User,
	opts ...LoginOption,
) (*protocol.CredentialAssertion, error) {
	ctx, op := rp.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, rp.instruments.Latency)()

	rp.instruments.Attempt(ctx)

	if user == nil {
		return nil, rp.failed(ctx, op.Error(ErrNilUser, "beginning webauthn login"))
	}

	assertion, session, err := rp.webauthn.BeginLogin(user, opts...)
	if err != nil {
		return nil, rp.failed(ctx, op.Error(err, "beginning webauthn login"))
	}

	if err = rp.save(ctx, op, CeremonyLogin, session); err != nil {
		return nil, err
	}

	return assertion, nil
}

// FinishLogin verifies an assertion response carried by an HTTP request
// against a known user, and returns the credential that answered it.
//
// The returned credential carries the authenticator's sign count, which the
// application is expected to write back: a count that fails to advance is how a
// cloned authenticator announces itself, and nothing can notice that unless the
// last one was stored.
//
// When that happens the credential comes back with Authenticator.CloneWarning
// set: two copies of the private key may be in use, and this login may be
// either one. The login still succeeds, with a logged warning and a count on
// webauthn_clone_warnings, unless the relying party was built with
// WithCloneRejection, in which case it fails with ErrClonedAuthenticator. A
// caller that does not opt into that has to read CloneWarning itself, and
// should not treat the login as an ordinary one: refuse it, ask for another
// factor, or flag the credential for its owner to replace. Writing the sign
// count back does not address it, because on a warning the count is the one
// already stored.
//
// Nothing here clears CloneWarning. If the application stores it and returns it
// from WebAuthnCredentials, every later login with that credential carries it
// too. The log line, the counter and the rejection concern only the login at
// hand, whatever was stored.
//
// The options given to BeginLogin are not a guarantee about the assertion that
// arrives here. An endpoint whose policy depends on one passes the matching
// FinishOption; see the package documentation.
func (rp *RelyingParty) FinishLogin(
	ctx context.Context,
	user User,
	r *http.Request,
	opts ...FinishOption,
) (*Credential, error) {
	ctx, op := rp.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, rp.instruments.Latency)()

	rp.instruments.Attempt(ctx)

	parsed, err := protocol.ParseCredentialRequestResponse(r)
	if err != nil {
		return nil, rp.failed(ctx, op.Error(err, "parsing webauthn assertion response"))
	}

	return rp.validateLogin(ctx, op, user, parsed, opts)
}

// FinishLoginBody is FinishLogin for a caller holding the assertion response as
// bytes rather than as an HTTP request.
func (rp *RelyingParty) FinishLoginBody(
	ctx context.Context,
	user User,
	body io.Reader,
	opts ...FinishOption,
) (*Credential, error) {
	ctx, op := rp.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, rp.instruments.Latency)()

	rp.instruments.Attempt(ctx)

	if body == nil {
		return nil, rp.failed(ctx, op.Error(ErrNilResponse, "parsing webauthn assertion response"))
	}

	parsed, err := protocol.ParseCredentialRequestResponseBody(body)
	if err != nil {
		return nil, rp.failed(ctx, op.Error(err, "parsing webauthn assertion response"))
	}

	return rp.validateLogin(ctx, op, user, parsed, opts)
}

// BeginDiscoverableLogin issues the assertion options for a login where the
// user is not known yet — the passkey names them — and stores the ceremony's
// state.
//
// The ceremony state it stores is marked as a discoverable login's, and
// FinishDiscoverableLogin refuses any other. That is what stops a discoverable
// assertion being answered against a ceremony that was begun for somebody in
// particular.
func (rp *RelyingParty) BeginDiscoverableLogin(
	ctx context.Context,
	opts ...LoginOption,
) (*protocol.CredentialAssertion, error) {
	ctx, op := rp.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, rp.instruments.Latency)()

	rp.instruments.Attempt(ctx)

	assertion, session, err := rp.webauthn.BeginDiscoverableLogin(opts...)
	if err != nil {
		return nil, rp.failed(ctx, op.Error(err, "beginning discoverable webauthn login"))
	}

	if err = rp.save(ctx, op, CeremonyDiscoverableLogin, session); err != nil {
		return nil, err
	}

	return assertion, nil
}

// FinishDiscoverableLogin verifies an assertion response whose user is
// identified by the credential itself, and returns that user alongside the
// credential that answered.
//
// handler resolves the raw credential ID and user handle the authenticator
// returned into a User. It is the application's, because only the application
// knows where its credentials are stored, and it is called once per ceremony.
//
// As with FinishLogin, what the endpoint requires of the assertion is stated
// here, with FinishOptions, rather than left to BeginDiscoverableLogin's.
//
// The sign count and Authenticator.CloneWarning on the returned credential are
// FinishLogin's too. CloneWarning means the passkey may have been cloned, and
// the login succeeds regardless unless the relying party was built with
// WithCloneRejection, so a caller that did not opt in has to read it and
// refuse, step up, or flag the credential.
func (rp *RelyingParty) FinishDiscoverableLogin(
	ctx context.Context,
	handler DiscoverableUserHandler,
	r *http.Request,
	opts ...FinishOption,
) (user User, credential *Credential, err error) {
	ctx, op := rp.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, rp.instruments.Latency)()

	rp.instruments.Attempt(ctx)

	parsed, err := protocol.ParseCredentialRequestResponse(r)
	if err != nil {
		return nil, nil, rp.failed(ctx, op.Error(err, "parsing webauthn assertion response"))
	}

	return rp.validateDiscoverableLogin(ctx, op, handler, parsed, opts)
}

// FinishDiscoverableLoginBody is FinishDiscoverableLogin for a caller holding
// the assertion response as bytes rather than as an HTTP request.
func (rp *RelyingParty) FinishDiscoverableLoginBody(
	ctx context.Context,
	handler DiscoverableUserHandler,
	body io.Reader,
	opts ...FinishOption,
) (user User, credential *Credential, err error) {
	ctx, op := rp.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, rp.instruments.Latency)()

	rp.instruments.Attempt(ctx)

	if body == nil {
		return nil, nil, rp.failed(ctx, op.Error(ErrNilResponse, "parsing webauthn assertion response"))
	}

	parsed, err := protocol.ParseCredentialRequestResponseBody(body)
	if err != nil {
		return nil, nil, rp.failed(ctx, op.Error(err, "parsing webauthn assertion response"))
	}

	return rp.validateDiscoverableLogin(ctx, op, handler, parsed, opts)
}

// createCredential is the half of FinishRegistration that both entry points
// share: consume the ceremony, then verify the attestation against it.
func (rp *RelyingParty) createCredential(
	ctx context.Context,
	op observability.Operation,
	user User,
	parsed *protocol.ParsedCredentialCreationData,
) (*Credential, error) {
	if user == nil {
		return nil, rp.failed(ctx, op.Error(ErrNilUser, "finishing webauthn registration"))
	}

	session, err := rp.consume(ctx, op, CeremonyRegistration, parsed.Response.CollectedClientData.Challenge)
	if err != nil {
		return nil, err
	}

	credential, err := rp.webauthn.CreateCredential(user, session.SessionData, parsed)
	if err != nil {
		return nil, rp.failed(ctx, op.Error(err, "verifying webauthn attestation"))
	}

	return credential, nil
}

// validateLogin is the half of FinishLogin that both entry points share.
func (rp *RelyingParty) validateLogin(
	ctx context.Context,
	op observability.Operation,
	user User,
	parsed *protocol.ParsedCredentialAssertionData,
	opts []FinishOption,
) (*Credential, error) {
	if user == nil {
		return nil, rp.failed(ctx, op.Error(ErrNilUser, "finishing webauthn login"))
	}

	session, err := rp.consume(ctx, op, CeremonyLogin, parsed.Response.CollectedClientData.Challenge)
	if err != nil {
		return nil, err
	}

	validated := &validatedUser{User: user}

	credential, err := rp.webauthn.ValidateLogin(validated, session.SessionData, parsed)
	if err != nil {
		return nil, rp.failed(ctx, op.Error(err, "verifying webauthn assertion"))
	}

	if err = rp.checkClone(ctx, op, validated, parsed); err != nil {
		return nil, rp.failed(ctx, op.Error(err, "checking the webauthn signature counter"))
	}

	if err = check(credential, opts); err != nil {
		return nil, rp.failed(ctx, op.Error(err, "checking what the webauthn login requires"))
	}

	return credential, nil
}

// validateDiscoverableLogin is the half of FinishDiscoverableLogin that both
// entry points share.
func (rp *RelyingParty) validateDiscoverableLogin(
	ctx context.Context,
	op observability.Operation,
	handler DiscoverableUserHandler,
	parsed *protocol.ParsedCredentialAssertionData,
	opts []FinishOption,
) (user User, credential *Credential, err error) {
	if handler == nil {
		return nil, nil, rp.failed(ctx, op.Error(ErrNilHandler, "finishing discoverable webauthn login"))
	}

	session, err := rp.consume(ctx, op, CeremonyDiscoverableLogin, parsed.Response.CollectedClientData.Challenge)
	if err != nil {
		return nil, nil, err
	}

	validated := &validatedUser{}

	_, credential, err = rp.webauthn.ValidatePasskeyLogin(validated.resolveWith(handler), session.SessionData, parsed)
	if err != nil {
		return nil, nil, rp.failed(ctx, op.Error(err, "verifying discoverable webauthn assertion"))
	}

	if err = rp.checkClone(ctx, op, validated, parsed); err != nil {
		return nil, nil, rp.failed(ctx, op.Error(err, "checking the discoverable webauthn signature counter"))
	}

	if err = check(credential, opts); err != nil {
		return nil, nil, rp.failed(ctx, op.Error(err, "checking what the discoverable webauthn login requires"))
	}

	return validated.User, credential, nil
}

// checkClone records a verified login whose signature counter suggests a cloned
// authenticator, and refuses it if the relying party was built to.
//
// It runs before the caller's FinishOptions, so that a login they refuse still
// leaves the warning behind: the signature was good, which is all the evidence
// of a second copy there will be.
func (rp *RelyingParty) checkClone(
	ctx context.Context,
	op observability.Operation,
	user *validatedUser,
	parsed *protocol.ParsedCredentialAssertionData,
) error {
	if !user.cloneSuspected(parsed) {
		return nil
	}

	op.Set(cloneWarningKey, true)
	op.Logger().Warn("webauthn signature counter did not advance, the authenticator may be cloned")
	rp.cloneWarnings.Add(ctx, 1)

	if rp.rejectClones {
		return ErrClonedAuthenticator
	}

	return nil
}

// save stores a ceremony's state, marked with the kind of ceremony it is, for
// as long as the ceremony has left to run.
func (rp *RelyingParty) save(
	ctx context.Context,
	op observability.Operation,
	ceremony Ceremony,
	issued *gowebauthn.SessionData,
) error {
	session := &SessionData{SessionData: *issued, Ceremony: ceremony}

	op.Set(challengeKey, session.Challenge)

	if err := rp.store.Save(ctx, session, rp.ttl(session)); err != nil {
		return rp.failed(ctx, op.Error(err, "storing webauthn ceremony session"))
	}

	return nil
}

// consume reads a ceremony's state back and removes it, so that the challenge
// cannot be answered twice, and refuses it if it was issued for another kind of
// ceremony than the one being finished. The refusal comes after the removal, so
// a mismatched attempt burns the challenge.
//
// A failure to consume is the ordinary one — an expired ceremony, a challenge this
// server never issued, a response replayed a second time — and it is recorded
// rather than merely returned, because those three are indistinguishable to the
// caller by design and only the log says which happened.
func (rp *RelyingParty) consume(
	ctx context.Context,
	op observability.Operation,
	ceremony Ceremony,
	challenge string,
) (*SessionData, error) {
	op.Set(challengeKey, challenge)

	session, err := rp.store.Consume(ctx, challenge)
	if err != nil {
		return nil, rp.failed(ctx, op.Error(err, "consuming webauthn ceremony session"))
	}

	if session.Ceremony != ceremony {
		return nil, rp.failed(ctx, op.Error(ErrCeremonyMismatch, "matching webauthn ceremony session"))
	}

	return session, nil
}

// ttl is how long a ceremony's state has to outlive the request that issued it.
//
// It is taken from the deadline the library stamped rather than from the
// configured timeout, so that a per-ceremony option that shortens or lengthens
// the ceremony moves its stored state with it. The configured timeout is the
// fallback for a session whose deadline is already behind it, so that the
// refusal is the ceremony's at its finish rather than the store's at its begin.
//
// A deadline that has exactly arrived is no deadline: a ceremony stored for
// zero is a ceremony every store refuses, so the boundary falls on the side of
// the configured timeout. The now it is measured against comes from the clock
// rather than from time.Now, which is what lets a test sit on that boundary
// instead of near it.
func (rp *RelyingParty) ttl(session *SessionData) time.Duration {
	if remaining := session.Expires.Sub(rp.clock.Now()); remaining > 0 {
		return remaining
	}

	return rp.ceremonyTimeout
}

// failed counts a failed ceremony step and hands the error back unchanged.
//
// It takes the already-recorded error rather than the description, so that the
// description stays a literal at the call site: a helper that formatted it
// would be a printf wrapper whose format string is never constant, which is a
// vet failure and, more to the point, one more indirection between a log line
// and the code that emitted it.
//
// Errors is a subset of Requests rather than a series beside it, so this counts
// only the failure; the attempt was counted when the step began.
func (rp *RelyingParty) failed(ctx context.Context, err error) error {
	rp.instruments.Failed(ctx)

	return err
}
