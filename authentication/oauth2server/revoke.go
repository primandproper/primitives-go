package oauth2server

import (
	"context"
	stderrors "errors"
	"net/http"
	"strconv"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/internal/lookup"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// revokeRetryAfter is how long a client is asked to wait before retrying a
// revocation the store could not make.
const revokeRetryAfter = 5 * time.Second

// RevokeHandler serves POST /revoke: RFC 7009 token revocation.
//
// The endpoint answers 200 for a token it revoked, a token it has never seen,
// and a token that was already dead. That is RFC 7009 §2.2, and the reason is
// worth stating because the alternative looks more helpful: an endpoint that
// answered 404 for an unknown token would let anybody enumerate which tokens
// exist by sending guesses at it.
//
// A store that failed is the exception, and is answered 503: the token may
// still be live, and a 200 would have the client discard it believing the
// session is over. See writeRevokeUnavailable.
//
// The client is authenticated first, and a token belonging to another client is
// treated as unknown. Without that, any registered client could revoke any
// other client's tokens by presenting them — an endpoint whose entire purpose
// is destructive and whose success is unverifiable from outside.
func (s *Server) RevokeHandler() http.Handler {
	return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		ctx, op := s.o11y.BeginCustom(req.Context(), operationName(endpointRevoke))
		defer s.end(ctx, op, endpointRevoke, s.clock.Now())

		s.ops.Attempt(ctx, metric.WithAttributes(attribute.String(endpointKey, endpointRevoke)))

		if err := req.ParseForm(); err != nil {
			writeProtocolError(res, s.fail(ctx, op, endpointRevoke,
				newProtocolError(http.StatusBadRequest, ErrorCodeInvalidRequest, "malformed request", err)))

			return
		}

		client, perr := s.authenticateClient(ctx, req)
		if perr != nil {
			perr = s.fail(ctx, op, endpointRevoke, perr)

			// The registration could not be read, so nothing was revoked. It is
			// the same outage as one met further down, and gets the same answer.
			if perr.status >= http.StatusInternalServerError {
				writeRevokeUnavailable(res)

				return
			}

			writeProtocolError(res, perr)

			return
		}

		op.Set(clientIDKey, client.ID)

		value := req.Form.Get(paramToken)
		if value == "" {
			// The one thing that is a request error rather than a silent 200:
			// there is nothing here to revoke, and answering 200 would tell a
			// client its sign-out worked when it never asked for one.
			writeProtocolError(res, s.fail(ctx, op, endpointRevoke,
				newProtocolError(http.StatusBadRequest, ErrorCodeInvalidRequest, "token is required", ErrEmptyIdentifier)))

			return
		}

		if !s.revoke(ctx, op, client, Hash(value), req.Form.Get(paramTokenTypeHint)) {
			// Counted here rather than through fail: the cause is already on the
			// operation, recorded where the store reported it.
			s.ops.Failed(ctx, metric.WithAttributes(
				attribute.String(endpointKey, endpointRevoke),
				attribute.String(errorCodeKey, ErrorCodeServerError),
			))
			writeRevokeUnavailable(res)

			return
		}

		// No body. RFC 7009 §2.2 specifies an empty 200, and there is nothing
		// to say: the client cannot be told whether the token existed.
		res.Header().Set("Cache-Control", "no-store")
		res.WriteHeader(http.StatusOK)
	})
}

// writeRevokeUnavailable answers a revocation the store could not make.
//
// RFC 7009 §2.2.1: "If the server responds with HTTP status code 503, the
// client must assume the token still exists and may retry after a reasonable
// delay. The server may include a "Retry-After" header in the response".
//
// There is no body, because the RFC defines none for this case. Nor does the
// status say whether the token exists: an outage is independent of the token
// presented.
func writeRevokeUnavailable(res http.ResponseWriter) {
	res.Header().Set("Cache-Control", "no-store")
	res.Header().Set("Retry-After", strconv.Itoa(int(revokeRetryAfter.Seconds())))
	res.WriteHeader(http.StatusServiceUnavailable)
}

// revoke ends whatever the presented digest names, if it belongs to client. It
// reports false when a store failure means the token may still be live.
//
// A failed lookup does not end the search, and does not matter if the other
// lookup finds the token and revokes it. If neither does, the token may be the
// one that could not be read.
//
// The hint is an optimization and nothing more, exactly as RFC 7009 §2.1 says:
// a wrong hint costs a second lookup rather than a failed revocation, because a
// client that mislabels its own token still meant to revoke it.
//
// Revoking a refresh token takes its whole family with it, which is the
// behavior a sign-out needs: the access token minted alongside it would
// otherwise keep working for the rest of its lifetime, and a user who signs out
// is asking for the session to be over now.
func (s *Server) revoke(ctx context.Context, op observability.Operation, client *Client, digest, hint string) bool {
	order := []string{hintAccessToken, hintRefreshToken}
	if hint == hintRefreshToken {
		order = []string{hintRefreshToken, hintAccessToken}
	}

	settled := true

	for _, kind := range order {
		found, ok := s.revokeOne(ctx, op, client, digest, kind)
		if found {
			return ok
		}

		settled = settled && ok
	}

	return settled
}

// revokeOne revokes one kind of token, reporting whether it found one that
// belongs to client, and whether the store answered. ok is false for a read or
// a write that failed, and true for a token that is simply not there.
func (s *Server) revokeOne(
	ctx context.Context,
	op observability.Operation,
	client *Client,
	digest, kind string,
) (found, ok bool) {
	if kind == hintRefreshToken {
		// Read rather than consumed. Consuming would mark the token redeemed,
		// so an honest rotation racing this sign-out would then look like a
		// replay — the endpoint that ends a session must not manufacture
		// evidence of an attack on the way past.
		token, err := s.store.GetRefreshToken(ctx, digest)
		if err != nil {
			return false, acknowledgeRevokeFailure(op, err, "reading refresh token for revocation")
		}

		if token.ClientID != client.ID {
			return false, true
		}

		// Reported to the observer once for the family rather than once per
		// record, and only when something was actually removed: a family the
		// store could not write is a sign-out the deployment did not get.
		revoked, written := s.revokeFamily(ctx, op, token.FamilyID, token.FamilyIssuedAt, "token revoked by its client")
		if revoked > 0 {
			s.observeRevocation(ctx, op, token.Subject, token.FamilyID)
		}

		return true, written
	}

	token, err := s.store.GetAccessToken(ctx, lookup.NewAccessToken(digest))
	if err != nil {
		return false, acknowledgeRevokeFailure(op, err, "reading access token for revocation")
	}

	if token.ClientID != client.ID {
		return false, true
	}

	if err = s.store.RevokeAccessToken(ctx, digest); err != nil {
		return true, acknowledgeRevokeFailure(op, err, "revoking access token")
	}

	s.revocations.Add(ctx, 1)
	op.Set(familyIDKey, token.FamilyID)
	s.observeRevocation(ctx, op, token.Subject, token.FamilyID)

	return true, true
}

// observeRevocation hands a completed revocation to the deployment's observer,
// if it declared one.
//
// The panic is recovered for the same reason metering recovers around a
// provider SDK: this is consumer code, it runs after the records are already
// gone, and a failing analytics callback turning a successful sign-out into a
// dropped connection would have the client retry a revocation that worked.
func (s *Server) observeRevocation(ctx context.Context, op observability.Operation, subject Subject, familyID string) {
	if s.revocationObserver == nil {
		return
	}

	defer func() {
		if recovered := recover(); recovered != nil {
			op.Acknowledge(platformerrors.Newf("%v", recovered), "revocation observer panicked")
		}
	}()

	s.revocationObserver(ctx, subject, familyID)
}

// acknowledgeRevokeFailure records a store failure during revocation, and
// reports whether the error was an answer rather than a failure.
//
// An absent token is an answer — it is most of what this endpoint is sent — so
// it is not recorded, and the client gets its 200. Anything else is a broken
// store, which RFC 7009 §2.2.1 answers with a 503: "the client must assume the
// token still exists and may retry after a reasonable delay".
func acknowledgeRevokeFailure(op observability.Operation, err error, description string) bool {
	if stderrors.Is(err, ErrNotFound) {
		return true
	}

	op.Acknowledge(err, "%s", description)

	return false
}
