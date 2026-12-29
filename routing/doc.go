/*
Package routing provides a declarative, type-safe HTTP router that generates an
OpenAPI 3 specification as routes are registered.

The primary type is Router: a concrete router that owns request decoding,
validation, response encoding, error mapping, and OpenAPI accumulation. Routes
are declared with typed handlers of the form func(ctx, In) (Out, error) via the
package-level generic functions (Get, Post, Put, Patch, Delete, Head). Because Go
interface methods cannot be generic, registration is done with these functions
rather than methods on the Router.

A Router is backed by a Backend — the pluggable seam that a concrete mux library
implements. Implementations ship for chi, the net/http.ServeMux standard library
(stdlib), julienschmidt/httprouter, and gin-gonic/gin. The Router builds
everything on top of the Backend's primitives and never depends on the library
directly, so the underlying router is swappable without touching route code:

	backend := chi.NewBackend(cfg, chi.WithLogger(logger), chi.WithTracerProvider(tracerProvider))
	r := routing.New(backend, encoder, routing.WithLogger(logger), routing.WithTitle("My API"))

	routing.Post(r, "/orgs/{orgID:uint64}/users", createUser, routing.WithSummary("Create user"))
	routing.Get(r, "/orgs/{orgID:uint64}", getOrg)

	r.MountOpenAPI("/openapi.json", "/docs")

# Unmatched requests

The backends answer a request that matches no route the same way, so changing
ROUTING_PROVIDER does not change what a health checker or a client sees:

	HEAD on a GET route              200 from the GET handler, with no body
	A method the path does not have  405, with an Allow header listing those it has
	OPTIONS, outside CORS            405, the same
	A trailing or doubled slash,     404, never a redirect
	a dot segment, or other case

A path is registered with a trailing slash or without one, and only that
spelling is served. How it is percent-escaped makes no difference, except that an
escaped slash is not a separator: a route for "/café/{id}" is served for
"/caf%C3%A9/x" on every backend. A colon in a pattern's fixed text is only text.

# Errors

A returned error becomes the platform APIError envelope, with the status derived
from the error's platform code. A service with an error wire format of its own
replaces that rendering wholesale with WithErrorEncoder, which decides the status
and the body while leaving serialization to the route's encoder:

	routing.WithErrorEncoder(func(ctx context.Context, err error) (int, any) {
		if errors.Is(err, platformerrors.ErrResourceInUse) {
			return http.StatusConflict, legacyError{Error: "resource is in use"}
		}

		return http.StatusInternalServerError, legacyError{Error: err.Error()}
	})

How an error is recorded follows the status it is sent as: a 5xx is logged at
ERROR and marks the span, a 4xx is logged at WARN and does not. The line between
them is between the service failing and a client sending something the route was
never going to accept — and on an unauthenticated route, recording the second as
the first hands every caller a way to write ERROR lines and error-marked spans
into the service's telemetry. A service that draws the line elsewhere passes
WithErrorClassifier; DefaultErrorSeverity is the rule it replaces.

# Response status

The status a route registers is the one it answers with, per WithResponseStatus,
and that is right for almost every route. Where it is not — an upsert answering
201 or 200 over a body that looks the same either way — the handler returns a
Result instead of a bare value:

	routing.Put(r, "/users/{userID:uuid}", func(ctx context.Context, in upsertUser) (routing.Result[user], error) {
		u, created, err := svc.Upsert(ctx, in)
		if err != nil {
			return routing.Result[user]{}, err
		}

		if !created {
			return routing.Result[user]{Value: u}, nil
		}

		return routing.Result[user]{
			Value:  u,
			Status: http.StatusCreated,
			Header: http.Header{"Location": {"/users/" + u.ID.String()}},
		}, nil
	}, routing.WithAdditionalResponse(http.StatusCreated, new(user), "created"))

A Result carries response headers for the same reason it carries the status:
the ones worth setting per response are the ones a chosen status implies —
Location on the 201, Retry-After on a 503. Content-Type, Content-Length,
Transfer-Encoding, and Connection are refused rather than honored, because the
encoder and net/http set those immediately afterwards and a handler's value
would be overwritten or would truncate the body; see ErrReservedResponseHeader.

Opting in changes nothing a client sees: the Result is unwrapped before
encoding, so the envelope, the generated schema, and the bytes on the wire are
the wrapped type's. A zero Status means the registered one and a nil Header sets
nothing, so the wrapper costs nothing on the paths that use neither.

The status rides the return value because it is one. Reaching it through the
context would put it where the signature says nothing can be, and would leave a
handler called directly in a test silently unable to set it.

Returning an error instead is a different statement, and usually a false one: an
unready readiness probe did what it was asked, and an error would be recorded as
a service fault on every poll. What a status says is what the caller should do
next — retry, re-authenticate, give up — which is also the line severity is drawn
on above. Detail about what happened belongs in the body.

# Request bodies

A body is decoded into the input struct's JSON fields. The case that does not fit
is a body that is itself a document — a GeoJSON polygon, a signed blob — on a
route that also binds parameters: there is no field for it to land in next to the
bound ones. A RawBody field receives it unparsed:

	type putGeoJSON struct {
		AreaID   uuid.UUID       `path:"areaID"`
		Document routing.RawBody
	}

	routing.Put(r, "/areas/{areaID:uuid}/geojson", storeGeoJSON,
		routing.WithRequestContentType("application/geo+json"),
		routing.WithMaxRequestBody(4<<20))

A decoded body has to arrive in a content type the Router's encoder accepts: its
own, or no Content-Type header at all, unless encoding.WithAcceptedContentTypes
adds more. Anything else is answered 415.

Every route's body is bounded, raw or decoded, at DefaultMaxRequestBody. Change it
with WithMaxRequestBody for one route or WithDefaultMaxRequestBody for all of
them; zero is no bound. A request over the bound is answered 413 without the
handler running.

Every route means the Handle ones too. Those have no binding step to enforce a
bound in, so the Router's default is applied to them as middleware, outside the
ones the route registers with — the webhook signature verifier that reads the
body reads a bounded one. A Handle route that must read as much as arrives, or
more than the default allows, registers through Router.MaxRequestBody, which is
what WithMaxRequestBody is to a typed route:

	r.MaxRequestBody(0).Handle(http.MethodPost, "/uploads/stream", stream)

LimitRequestBody is that middleware, exported for a handler that wants the bound
where the Router is not the one applying it.

Path parameters use an inline typed syntax — "/users/{id:uint64}" — which drives
both runtime binding and the generated parameter schema. Query, header, cookie,
and body values are bound from struct tags on the typed input.

A field with a path, query, header, or cookie tag is set from that parameter and
nothing else. What a body says for the field is ignored, whatever its type, so a
field whose parameter is absent or empty holds its zero value. Naming the field
is not an unknown-field error either. An input type with an unmarshal method of
its own, or one promoted from an embedded type, is still given the whole body,
and that method decides what it refuses; the parameter fields are zeroed after it.
So is one that embeds a pointer to an unexported struct, or an unexported struct
whose name, capitalized, is another field's: there a value for a parameter field
has to fit the field, and is then discarded.

A path parameter is always required. A query, header, or cookie field tagged
required:"true" is too: the generated document says so, and a request without the
parameter is answered 400, naming it, without the handler running. A parameter
that is present but empty satisfies the tag, as it does in OpenAPI, and leaves the
field at its zero value: with

	Tenant string `query:"tenant" required:"true"`

"?tenant=" reaches the handler and a request with no tenant key does not. An input
that must not be empty says so in its ValidateWithContext method.

A slice-typed query field takes every occurrence of its key, in order, skipping
empty ones: "?tag=a&tag=b" binds []string{"a", "b"}. A parameter field of a type
that cannot be bound — a map, a struct that does not parse itself from text, a
slice anywhere but the query — panics at registration, as []byte does. So does a
header field named Host, which net/http moves out of the request's headers.

An input, output, or additional response type that embeds itself, directly or
through other embedded types, also panics at registration, and so does one with a
documented field of such a type. A type that refers to itself through a named
field, such as Children []*Node, is fine.

A path parameter may carry reserved characters. "{name}" is a single segment, so
a value containing a slash goes on the wire percent-escaped — "a/b" as "a%2Fb" —
or the URL addresses something else. Every Backend matches on the escaped path,
which keeps the escaped separator inside the segment, and hands the handler the
decoded value, so a route bound to such a value reads the same on every backend:

	// GET /files/reports%2F2026%2Fq1.csv
	routing.Get(r, "/files/{key}", func(ctx context.Context, in getFile) (*file, error) {
		return store.Fetch(ctx, in.Key) // in.Key == "reports/2026/q1.csv"
	})

# Timeouts

A backend cancels a request's context after DefaultRequestTimeout, and answers
504 if the handler returns without having responded. RequestTimeout in the config
package, or WithRequestTimeout on a backend, changes that for every route. The
RequestTimeout middleware changes it for one, which is how a server-sent-events
or long-poll route outlives it:

	r.Handle(http.MethodGet, "/events", stream, routing.RequestTimeout(0))

# Request IDs

Every request has an ID, which a backend's RequestIDFunc returns. It is the
client's X-Request-Id when that is at most 128 ASCII letters, digits and
"-_.:;/+=@" characters, and a generated one otherwise. A logger
from observability/logging records it for any request given to WithRequest.

# Security headers

SecurityHeaders in the config package, or WithSecurityHeaders on a backend, sets
X-Content-Type-Options, X-Frame-Options and Strict-Transport-Security on every
response. They are off by default. See SecurityHeaders before turning on HSTS,
which a browser remembers.

# Client address

A request's RemoteAddr is the address of the connection it arrived on, and
forwarding headers are ignored, because any client can send them. A server
behind proxies says how many with TrustedProxyHops in the config package, or
WithTrustedProxyHops on a backend. It is a count of the proxies that append to
X-Forwarded-For, and RemoteAddr becomes the entry that many from the right.

	Directly exposed           0, the default: RemoteAddr is the peer
	Behind one load balancer   1: RemoteAddr is the last X-Forwarded-For entry

With one load balancer, a client at 198.51.100.7 that forges a header arrives as
"X-Forwarded-For: 6.6.6.6, 198.51.100.7". The balancer wrote the last entry, so
the client address is 198.51.100.7. A CDN in front of the balancer makes it 2.

A count higher than the real one reads an entry the client wrote. The count also
trusts every connection, so when it is above 0 the server must be reachable only
through those proxies: a client that connects directly can write the whole
header. When the header has too few entries, or the chosen one is not an IP
address, RemoteAddr stays the peer address. X-Real-IP and True-Client-IP are
never read.

Server spans record the same address, without a port: chi's as http.client_ip,
the other backends' as client.address. A trace sampler is the exception. It runs
before the address is corrected, so it sees the first X-Forwarded-For entry and
must not trust it.

An address taken from the header has no port, so RemoteAddr is then a bare IP.
PeerAddress returns the connection's own address either way, so an audit log can
record both.

# Security

The router does not model security, in either direction.

Enforcement is middleware, declared where the route is registered, next to the
handler it guards:

	routing.Get(r, "/recipes/{id:uuid}", readRecipe,
		routing.WithMiddleware(authz.Require(ReadRecipesPermission)))

The generated document carries no security requirement either. A service that
wants one writes it through Spec(), which returns the live *openapi3.Spec:
SetHTTPBearerTokenSecurity, SetAPIKeySecurity, and SetHTTPBasicSecurity declare
the common schemes, and Components.SecuritySchemesEns() reaches the rest.

Both omissions are deliberate, and the second is why there is no route option for
the first. A requirement recorded on an operation and a requirement enforced at
runtime are two different statements, and a registration option can only make
one of them: it annotates the operation and never sees the request. An option
that made that statement while reading like it made the other would document a
route as protected while it served anyone, which is the one documentation bug
that costs more than no documentation at all.
*/
package routing
