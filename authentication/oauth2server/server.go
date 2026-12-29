package oauth2server

import (
	"context"
	stderrors "errors"
	"net/http"
	"slices"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/internal/lookup"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/routing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// serviceName names this package's loggers, spans, and instruments.
const serviceName = "oauth2server"

// Server is an OAuth 2.1 authorization server: the five endpoints, the grant
// logic behind them, and nothing about who the resource owner is.
//
// It is a concrete type rather than an interface because there is one
// implementation of the protocol and there is not going to be a second. What
// swaps is underneath it — the Store — and beside it, in the seams a
// deployment owns: SubjectAuthenticator, the optional SubjectResolver and the
// ClientTrust that goes with it, LoginRenderer, and ConsentRenderer.
type Server struct {
	store              Store
	authenticator      SubjectAuthenticator
	resolver           SubjectResolver
	clientTrust        ClientTrust
	renderer           LoginRenderer
	consentRenderer    ConsentRenderer
	policy             RegistrationPolicy
	registrationGate   routing.Middleware
	revocationObserver RevocationObserver
	clock              clockReader
	o11y               observability.Observer

	ops *metrics.OperationSet

	codesIssued       metrics.Int64Counter
	tokensIssued      metrics.Int64Counter
	clientsRegistered metrics.Int64Counter
	reuseDetected     metrics.Int64Counter
	revocations       metrics.Int64Counter

	issuer               string
	serviceDocumentation string

	scopes    []string
	resources []string

	codeTTL         time.Duration
	accessTTL       time.Duration
	refreshTTL      time.Duration
	registrationTTL time.Duration

	// maxSessionLifetime bounds a token family's whole life. Zero is no bound.
	maxSessionLifetime time.Duration

	detectRefreshReuse  bool
	dynamicRegistration bool
}

// clockReader is the sliver of clock.Clock this server uses. Naming it keeps
// the field's purpose visible: nothing here sleeps or ticks, it only stamps.
type clockReader interface {
	Now() time.Time
}

// NewServer builds an authorization server.
//
// issuer, store, and authenticator are parameters rather than options because
// none of them has a defensible default. An issuer is what every metadata
// document and every audience check is derived from; a store is where the state
// lives, and an implicit in-memory one would work in every test and fail every
// login behind a load balancer; a SubjectAuthenticator is the only thing that
// knows who the human is, and a default would be a server that issues codes to
// whoever asks.
//
// Everything else is an option, observability included.
func NewServer(issuer string, store Store, authenticator SubjectAuthenticator, opts ...Option) (*Server, error) {
	normalized, err := normalizeIssuer(issuer)
	if err != nil {
		return nil, err
	}

	if store == nil {
		return nil, ErrNilStore
	}

	if authenticator == nil {
		return nil, ErrNilAuthenticator
	}

	o := newServerOptions(opts)

	s := &Server{
		store:                store,
		authenticator:        authenticator,
		resolver:             o.subjectResolver,
		clientTrust:          o.clientTrust,
		renderer:             o.loginRenderer,
		consentRenderer:      o.consentRenderer,
		policy:               o.registrationPolicy,
		registrationGate:     o.registrationLimiter,
		revocationObserver:   o.revocationObserver,
		clock:                o.clock,
		o11y:                 observability.NewObserver(serviceName, o.logger, o.tracerProvider),
		issuer:               normalized,
		serviceDocumentation: o.serviceDocumentation,
		scopes:               slices.Clone(o.scopes),
		resources:            slices.Clone(o.resources),
		codeTTL:              o.codeTTL,
		accessTTL:            o.accessTTL,
		refreshTTL:           o.refreshTTL,
		registrationTTL:      o.registrationTTL,
		maxSessionLifetime:   o.maxSessionLifetime,
		detectRefreshReuse:   o.detectRefreshReuse,
		dynamicRegistration:  o.dynamicRegistration,
	}

	if s.ops, err = metrics.NewOperationSet(o.metricsProvider, serviceName); err != nil {
		return nil, err
	}

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	if s.codesIssued, err = mp.NewInt64Counter(serviceName + "_codes_issued"); err != nil {
		return nil, platformerrors.Wrap(err, "creating authorization codes issued counter")
	}
	if s.tokensIssued, err = mp.NewInt64Counter(serviceName + "_tokens_issued"); err != nil {
		return nil, platformerrors.Wrap(err, "creating tokens issued counter")
	}
	if s.clientsRegistered, err = mp.NewInt64Counter(serviceName + "_clients_registered"); err != nil {
		return nil, platformerrors.Wrap(err, "creating clients registered counter")
	}
	if s.reuseDetected, err = mp.NewInt64Counter(serviceName + "_refresh_reuse_detected"); err != nil {
		return nil, platformerrors.Wrap(err, "creating refresh reuse counter")
	}
	if s.revocations, err = mp.NewInt64Counter(serviceName + "_revocations"); err != nil {
		return nil, platformerrors.Wrap(err, "creating revocations counter")
	}

	return s, nil
}

// Issuer returns the normalized issuer URL. It is what a resource server puts
// in its own metadata's authorization_servers, so it is exported rather than
// left for a caller to re-derive from the string it passed in — the
// normalization is the point.
func (s *Server) Issuer() string { return s.issuer }

// Metadata returns the RFC 8414 discovery document this server publishes.
//
// It is derived rather than configured, so what it advertises and what the
// endpoints do cannot disagree: the auth methods listed are the ones /token
// verifies, the grant types are the ones it implements, S256 is the only
// challenge method because it is the only one VerifyPKCE accepts, and
// registration_endpoint is absent entirely from a server built with
// WithDynamicRegistration(false), which is the one field here a deployment can
// turn off.
func (s *Server) Metadata() AuthorizationServerMetadata {
	registrationEndpoint := ""
	if s.dynamicRegistration {
		registrationEndpoint = s.issuer + PathRegister
	}

	return AuthorizationServerMetadata{
		Issuer:                 s.issuer,
		AuthorizationEndpoint:  s.issuer + PathAuthorize,
		TokenEndpoint:          s.issuer + PathToken,
		RegistrationEndpoint:   registrationEndpoint,
		RevocationEndpoint:     s.issuer + PathRevoke,
		ServiceDocumentation:   s.serviceDocumentation,
		ScopesSupported:        slices.Clone(s.scopes),
		ResponseTypesSupported: []string{ResponseTypeCode},
		GrantTypesSupported:    []string{GrantTypeAuthorizationCode, GrantTypeRefreshToken},
		TokenEndpointAuthMethodsSupported: []string{
			AuthMethodNone, AuthMethodClientSecret, AuthMethodClientBasic,
		},
		CodeChallengeMethodsSupported: []string{CodeChallengeMethodS256},
		RevocationEndpointAuthMethodsSupported: []string{
			AuthMethodNone, AuthMethodClientSecret, AuthMethodClientBasic,
		},
		AuthorizationResponseIssParameterSupported: true,
	}
}

// MetadataPath is the request path the discovery document is served at.
//
// RFC 8414 §3.1 puts the well-known path between the issuer's host and its own
// path, so for https://auth.example/tenant1 it is
// /.well-known/oauth-authorization-server/tenant1, and for an issuer with no
// path it is PathAuthorizationServerMetadata. Handler and Mount serve it there;
// it is exported for a deployment that routes MetadataHandler itself.
func (s *Server) MetadataPath() string {
	_, path := wellKnownLocation(s.issuer, PathAuthorizationServerMetadata)

	return path
}

// endpointPath is the request path one endpoint is served at: under the
// issuer's path, which is where Metadata advertises it.
func (s *Server) endpointPath(endpoint string) string {
	_, issuerPath, _ := splitIdentifier(s.issuer)

	return issuerPath + endpoint
}

// Handler returns every endpoint on one http.Handler, for a caller not using
// routing.
//
// Each is served at the path of the URL the discovery document gives for it, so
// an issuer with a path has its endpoints under that path, and the document
// itself at MetadataPath, which is not under it. The handler therefore belongs
// at the root of the host, with nothing stripping the issuer's path in front of
// it. A deployment behind a proxy that does strip it routes the individual
// handlers instead: MetadataHandler, AuthorizeHandler and the rest.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.Handle("GET "+s.MetadataPath(), s.MetadataHandler())
	mux.Handle("GET "+s.endpointPath(PathAuthorize), s.AuthorizeHandler())
	mux.Handle("POST "+s.endpointPath(PathAuthorize), s.AuthorizeHandler())
	mux.Handle("POST "+s.endpointPath(PathToken), s.TokenHandler())
	mux.Handle("POST "+s.endpointPath(PathRevoke), s.RevokeHandler())

	// Absent rather than answering 404 from the handler, so that the routes
	// this returns are the routes the discovery document names.
	if s.dynamicRegistration {
		mux.Handle("POST "+s.endpointPath(PathRegister), s.RegisterHandler())
	}

	return mux
}

// Mount registers every endpoint on a routing.Router, with middleware applied
// to all of them.
//
// The paths are the ones Handler serves, and are from the root of the host: an
// issuer's own path is already in them. So r is the root router, not a Group
// with the issuer's path as its prefix.
//
// The routes are raw handlers rather than typed ones, and record no OpenAPI
// operation. That is not a shortcut: these endpoints are specified elsewhere —
// form-encoded requests, 302 responses carrying credentials in a query string,
// an HTML login page — and a generated schema describing them would be a second,
// worse copy of RFC 6749 that a client author would be wrong to read.
//
// The middleware slot applies to all six endpoints, which is what to reach for
// when the whole surface needs the same thing. It is not where /register's rate
// limit goes: that endpoint is the one here an anonymous caller can write rows
// through, so it wants a bound the other five do not, and
// WithRegistrationLimiter puts one inside RegisterHandler — where Handler and a
// deployment mounting the endpoint by hand get it too. A deployment that does
// not want the endpoint at all says so with WithDynamicRegistration(false),
// which takes it out of the discovery document as well as off the router.
func (s *Server) Mount(r *routing.Router, middleware ...routing.Middleware) {
	r.Handle(http.MethodGet, s.MetadataPath(), s.MetadataHandler(), middleware...)
	r.Handle(http.MethodGet, s.endpointPath(PathAuthorize), s.AuthorizeHandler(), middleware...)
	r.Handle(http.MethodPost, s.endpointPath(PathAuthorize), s.AuthorizeHandler(), middleware...)
	r.Handle(http.MethodPost, s.endpointPath(PathToken), s.TokenHandler(), middleware...)
	r.Handle(http.MethodPost, s.endpointPath(PathRevoke), s.RevokeHandler(), middleware...)

	// Not routed at all under WithDynamicRegistration(false); see Metadata,
	// which stops naming it in the same breath.
	if s.dynamicRegistration {
		r.Handle(http.MethodPost, s.endpointPath(PathRegister), s.RegisterHandler(), middleware...)
	}
}

// MetadataHandler serves the RFC 8414 discovery document.
func (s *Server) MetadataHandler() http.Handler {
	return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		ctx, op := s.o11y.Begin(req.Context())
		defer op.End()

		s.ops.Attempt(ctx, metric.WithAttributes(attribute.String(endpointKey, endpointMetadata)))

		// Cacheable, unlike everything else here: it carries no credential, it
		// changes only on redeploy, and a client that re-fetches it on every
		// login is a client hitting this server once per login for a constant.
		res.Header().Set("Cache-Control", "public, max-age=3600")

		writeMetadata(res, s.Metadata())
	})
}

// Authenticate resolves a bearer token to the record behind it, for a resource
// server running in this process.
//
// It is the other half of the decision to make access tokens opaque: with a
// signed token a resource server verifies a signature locally, and with this
// one it asks. What it buys is that a revoked token stops working on the next
// request rather than at the end of its lifetime — see the package doc, which
// argues the trade rather than assuming it.
//
// A resource server in a *different* process cannot call this, and this package
// deliberately ships no introspection endpoint for it to call instead: RFC 7662
// introspection is an authenticated endpoint with its own client credentials
// and its own caching questions, and adding one on the way past would be
// shipping a second protocol nobody asked for. Either give that process a
// Server of its own over the same database, and call this on it, or hold the
// resource server in the same process.
func (s *Server) Authenticate(ctx context.Context, bearer string) (*AccessToken, error) {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	if bearer == "" {
		return nil, ErrEmptyIdentifier
	}

	token, err := s.store.GetAccessToken(ctx, lookup.NewAccessToken(Hash(bearer)))
	if err != nil {
		// An unusable token is the ordinary case at a resource server — every
		// expired session produces one — so it is not recorded as a fault. A
		// store that is actually broken is.
		if stderrors.Is(err, ErrNotFound) {
			return nil, err
		}

		return nil, op.Error(err, "reading access token")
	}

	// The registration has to still be there. A token outliving its client is a
	// session held by something nobody can authenticate as any more, and until a
	// sweep reaches a registration that lapsed, this read is all that stops it.
	if _, err = s.store.GetClient(ctx, token.ClientID); err != nil {
		if stderrors.Is(err, ErrNotFound) {
			return nil, platformerrors.Wrap(ErrExpired, "the client this access token was issued to is not registered")
		}

		return nil, op.Error(err, "reading the client an access token was issued to")
	}

	return token, nil
}

// now reads the clock at the resolution every stamped time uses, so records
// written here compare the same way against a database column and against a
// map entry.
func (s *Server) now() time.Time {
	return s.clock.Now().UTC().Truncate(time.Microsecond)
}

// DeleteClient ends a registration and every session it was issued.
//
// It is the operation a deployment reaches for when a client has to go — an
// administrator revoking an integration, a registration found to be abusive —
// and it is one Store call rather than a delete followed by a revocation,
// because the store owes that the two happen together: a client deleted and its
// tokens left alive is a client nobody can authenticate as any more, holding
// sessions that keep working until they expire. Its unredeemed authorization
// codes go with it.
//
// A client that was never registered, or is already gone, is not an error.
func (s *Server) DeleteClient(ctx context.Context, clientID string) error {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	if clientID == "" {
		return ErrEmptyIdentifier
	}

	op.Set(clientIDKey, clientID)

	if err := s.store.DeleteClient(ctx, clientID); err != nil {
		return op.Error(err, "deleting client registration")
	}

	op.Logger().WithValue(clientIDKey, clientID).Info("client registration deleted")

	return nil
}

// tokenPair is what one grant mints: the two records the store writes, and the
// response the client is sent once it has.
type tokenPair struct {
	access   *AccessToken
	refresh  *RefreshToken
	response *TokenResponse
}

// pairSpec is everything a minted pair carries that is decided by the grant
// rather than by the server's lifetimes.
type pairSpec struct {
	// familyStarted is when the family was first issued. It is copied onto
	// the refresh token, and it is what WithMaxSessionLifetime measures from.
	familyStarted time.Time

	subject Subject

	clientID string
	familyID string

	// accessScopes are what the access token carries, and what the response
	// reports. A refresh request may narrow them.
	accessScopes []string
	// refreshScopes are what the refresh token carries: the whole grant, however
	// little of it this access token was asked to hold. RFC 6749 §6 requires a
	// rotated refresh token to keep the scope of the one it replaces.
	refreshScopes []string
	audience      []string
	resources     []string
}

// mintTokenPair builds an access token and a refresh token in one family,
// without writing either.
//
// Writing is the store's, inside the same operation that consumes the
// credential being exchanged — see Store. That is why this returns records
// rather than storing them: under the old consume-then-create sequence, the
// order of the two writes was this function's to choose and either order left
// something wrong on a failure between them. Inside a composite there is no
// between.
//
// Under WithMaxSessionLifetime neither token outlives the family's bound, so a
// session ends when the bound says rather than up to a refresh lifetime later,
// and so that the bound is also the family's last possible token expiry — the
// instant a revocation of it has to be remembered until.
func (s *Server) mintTokenPair(ctx context.Context, now time.Time, spec *pairSpec) (*tokenPair, error) {
	accessExpiry, refreshExpiry := now.Add(s.accessTTL), now.Add(s.refreshTTL)

	if s.maxSessionLifetime > 0 {
		end := spec.familyStarted.Add(s.maxSessionLifetime)
		accessExpiry, refreshExpiry = minTime(accessExpiry, end), minTime(refreshExpiry, end)
	}

	accessValue, accessHash, err := mintCredential(ctx)
	if err != nil {
		return nil, err
	}

	refreshValue, refreshHash, err := mintCredential(ctx)
	if err != nil {
		return nil, err
	}

	return &tokenPair{
		access: &AccessToken{
			IssuedAt:  now,
			ExpiresAt: accessExpiry,
			Hash:      accessHash,
			ClientID:  spec.clientID,
			FamilyID:  spec.familyID,
			Subject:   spec.subject,
			Scopes:    spec.accessScopes,
			Audience:  spec.audience,
		},
		refresh: &RefreshToken{
			IssuedAt:       now,
			ExpiresAt:      refreshExpiry,
			FamilyIssuedAt: spec.familyStarted,
			Hash:           refreshHash,
			ClientID:       spec.clientID,
			FamilyID:       spec.familyID,
			Subject:        spec.subject,
			Scopes:         spec.refreshScopes,
			Audience:       spec.audience,
			Resources:      spec.resources,
		},
		response: &TokenResponse{
			AccessToken:  accessValue,
			TokenType:    TokenTypeBearer,
			ExpiresIn:    int64(accessExpiry.Sub(now).Seconds()),
			RefreshToken: refreshValue,
			Scope:        joinScopes(spec.accessScopes),
		},
	}, nil
}

// revocationDeadline is how long the store has to remember that a family was
// revoked: until the last token the family could hold has expired.
//
// Under WithMaxSessionLifetime that is the family's start plus the bound,
// because mintTokenPair cuts every token short at it. Without one it is a
// refresh lifetime from now, which is the longest any token minted up to this
// instant can last.
func (s *Server) revocationDeadline(familyStarted time.Time) time.Time {
	if s.maxSessionLifetime > 0 && !familyStarted.IsZero() {
		return familyStarted.Add(s.maxSessionLifetime)
	}

	return s.now().Add(s.refreshTTL)
}

// minTime returns the earlier of two instants.
func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}

	return a
}

// TokenResponse is the RFC 6749 §5.1 successful token response.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
	ExpiresIn    int64  `json:"expires_in"`
}

// newFamilyID mints the identifier that ties one authorization's tokens
// together.
//
// identifiers.New rather than crypto/rand, deliberately, and it is the one
// value in this package that is not a bearer credential: it never leaves the
// store, it authorizes nothing, and being sortable makes a family's rows sit
// together in an index and in a log.
func newFamilyID() string {
	return identifiers.New()
}

// fail records a protocol error and returns it, so a handler's error path is
// one line.
func (s *Server) fail(ctx context.Context, op observability.Operation, endpoint string, err *protocolError) *protocolError {
	s.ops.Failed(ctx, metric.WithAttributes(
		attribute.String(endpointKey, endpoint),
		attribute.String(errorCodeKey, err.code),
	))

	// A 4xx is the client being told it got something wrong, which is not this
	// server's fault and not something to wake anyone for; a 5xx is. Both are
	// on the operation, at the severity the status says.
	if err.status >= http.StatusInternalServerError {
		op.Acknowledge(err, "handling oauth2 request")
	} else {
		op.Logger().WithError(err).Info("refusing oauth2 request")
	}

	return err
}

// end closes one endpoint's operation and records its latency.
//
// Its counterpart, the o11y.BeginCustom that opens the span, is deliberately
// left at each handler's own call site rather than factored in here beside
// this. The context every store call and every seam receives has to be
// visibly derived from req.Context(), and a helper that returned one built
// somewhere else would hide that from a reader and from contextcheck alike —
// on the one path where a cancelled request must actually stop the work.
func (s *Server) end(ctx context.Context, op observability.Operation, endpoint string, startedAt time.Time) {
	s.ops.Latency.Record(ctx,
		float64(s.clock.Now().Sub(startedAt).Milliseconds()),
		metric.WithAttributes(attribute.String(endpointKey, endpoint)),
	)

	op.End()
}

// operationName is the span name one endpoint's requests carry.
func operationName(endpoint string) string {
	return serviceName + "." + endpoint
}
