package http

import (
	"context"
	"database/sql"
	"errors"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	"github.com/primandproper/primitives-go/v3/cryptography/requestsigning"
	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/encoding"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/idempotency"
	"github.com/primandproper/primitives-go/v3/ratelimiting"
	textsearch "github.com/primandproper/primitives-go/v3/search/text"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"
	"github.com/primandproper/primitives-go/v3/sms"
)

// PlatformMapper maps platform-level errors to HTTP error codes and messages.
// It does not depend on any domain.
//
// "Platform" is a narrower word here than it looks. It means the primitives —
// database, encoding, circuitbreaking, ratelimiting, idempotency, requestsigning, the two
// search indexes, sms, and the platformerrors sentinels — and nothing built on
// them.
// The mappings for dataprivacy, links, operations and sessions used to live in
// this switch and now live beside their own sentinels, as dataprivacy.HTTPMapper
// and its three counterparts, registered with RegisterHTTPErrorMapper. That is
// what lets this package be depended on by the tier it maps for instead of
// depending on it.
//
// The practical consequence is that those four map only once somebody has
// registered them. service.Register does it for a service built from a
// service.Config; a service assembled by hand registers them itself.
var PlatformMapper HTTPErrorMapper = platformMapper{}

type platformMapper struct{}

func (platformMapper) Map(err error) (code ErrorCode, msg string, ok bool) {
	if err == nil {
		return ErrNothingSpecific, "", false
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrDataNotFound, "data not found", true
	case errors.Is(err, database.ErrUserAlreadyExists):
		return ErrUserAlreadyExists, "user already exists", true
	case errors.Is(err, circuitbreaking.ErrCircuitBroken):
		return ErrCircuitBroken, "service temporarily unavailable", true
	case errors.Is(err, platformerrors.ErrPermissionDenied):
		// The message is a constant rather than anything derived from the error:
		// naming the missing permission would disclose the permission taxonomy to
		// a caller that just failed to authorize.
		return ErrUserIsNotAuthorized, "permission denied", true
	case errors.Is(err, platformerrors.ErrResourceInUse):
		return ErrResourceConflict, "resource is in use", true
	// Ordered before ErrNotEntitled, which it does not wrap, but which is the
	// broader of the two: an account that has spent its allowance is entitled,
	// and an account that is not entitled has no allowance to spend. Checking the
	// specific one first keeps a caller that wraps both from collapsing into the
	// vaguer answer.
	case errors.Is(err, platformerrors.ErrQuotaExhausted):
		// The message says nothing about the limit, the feature, or how much is
		// left. What remains is on the decision the handler already has, where it
		// can be rendered next to an upgrade link rather than leaked to whoever
		// probes an endpoint for the shape of somebody else's plan.
		return ErrQuotaExhausted, "quota exhausted for the current billing period", true
	case errors.Is(err, platformerrors.ErrNotEntitled):
		return ErrNotEntitled, "not entitled", true
	case errors.Is(err, ratelimiting.ErrRateLimited):
		// The message says nothing about the limit or the key it was counted
		// against. Both are useful to an operator and useful to an attacker
		// probing for the threshold; when a limiter can say when to come back,
		// that answer belongs in Retry-After, where a client can act on it.
		return ErrTooManyRequests, "too many requests", true
	// Ordered before ErrInvalidSignature, which it does not wrap, but the pair
	// reads as one decision: a stale signature is the only verification failure
	// with a cause the caller can diagnose, so it is the only one told what to
	// fix. Neither message says anything about the key.
	case errors.Is(err, requestsigning.ErrStaleSignature):
		return ErrInvalidRequestSignature, "request signature timestamp outside tolerance", true
	case errors.Is(err, requestsigning.ErrInvalidSignature):
		return ErrInvalidRequestSignature, "invalid request signature", true
	case errors.Is(err, idempotency.ErrInFlight):
		return ErrIdempotencyKeyInFlight, "a request with this idempotency key is already in progress", true
	case errors.Is(err, idempotency.ErrFingerprintMismatch):
		return ErrIdempotencyKeyReused, "this idempotency key was already used for a different request", true
	// A malformed key is ordinary bad input, not an idempotency outcome, so it
	// gets the input code and a 400 rather than one of the codes above.
	case errors.Is(err, idempotency.ErrKeyRequired),
		errors.Is(err, idempotency.ErrKeyTooLong),
		errors.Is(err, idempotency.ErrKeyInvalid):
		return ErrValidatingRequestInput, "invalid idempotency key", true
	// The three refusals a text index makes about the request rather than about
	// itself. Each gets the code its remedy needs — see ErrInvalidSearchCursor
	// and ErrSearchWindowExceeded on why two of them are not the general input
	// code. None of the messages names the backend or the ceiling: which engine
	// is behind the interface is not something a client should be branching on,
	// and the depth at which paging stops is an implementation detail that
	// changes with an index setting.
	case errors.Is(err, textsearch.ErrInvalidCursor):
		return ErrInvalidSearchCursor, "invalid search cursor", true
	case errors.Is(err, textsearch.ErrResultWindowExceeded):
		return ErrSearchWindowExceeded, "search pagination limit reached; narrow the query", true
	case errors.Is(err, textsearch.ErrEmptyQueryProvided):
		return ErrValidatingRequestInput, "search query must not be empty", true
	// The vector index's request-shaped refusals. A missing vector is the same
	// answer as a missing row, and the other two are a query the index cannot
	// evaluate: a zero-length embedding, or one of the wrong width for the index
	// it was sent to. The dimensions are not in the message — an index's width is
	// a property of the model behind it, and a caller that got it wrong has it in
	// their own request.
	//
	// The rest of the search sentinels are deliberately absent, and the audit
	// that left them out is worth stating. vectorsearch's ErrNilConfig,
	// ErrNilDatabaseClient, ErrInvalidMetric, ErrInvalidDimension and
	// ErrIndexMismatch, pgvector's ErrInvalidIdentifier and ErrSchemaMissing, and
	// elasticsearch's ErrNotReady are all raised while wiring an index up or
	// building a query in code, never in answer to something a client sent. They
	// reach a client only through a service that shipped broken, and a 500 is the
	// honest answer to that. qdrant's ErrUnexpectedStatus is the one that is
	// neither: it is the index's own dependency misbehaving, which is a 500 for
	// the same reason every other unwrapped provider failure is one.
	//
	// searchfilter's ErrInvalidFilter and ErrUnsupportedFilter are absent for a
	// different reason. They are usually a filter built wrong in code, but a value
	// a client supplied can cause them too: one with a NUL in it, or one starting
	// with a hyphen on Algolia. The error does not say which it was, so it stays a
	// 500, and a service that filters on client input validates it first.
	//
	// That they are all provider-package sentinels is not a coincidence. This
	// mapper imports the packages it maps, and importing a provider would put
	// that vendor's client — the whole Elasticsearch transport stack, in the worst
	// case — into every binary that answers an error. The sentinels a client has
	// to act on therefore live beside the interface, where both transports can
	// reach them for the cost of the interface package.
	case errors.Is(err, vectorsearch.ErrNotFound):
		return ErrDataNotFound, "vector not found", true
	case errors.Is(err, vectorsearch.ErrEmptyEmbedding):
		return ErrValidatingRequestInput, "embedding must not be empty", true
	case errors.Is(err, vectorsearch.ErrDimensionMismatch):
		return ErrValidatingRequestInput, "embedding does not match the index dimension", true
	// The three refusals a text-message provider makes about the message rather
	// than about itself. They are sms's own sentinels rather than an adapter's,
	// for the reason the search ones are: this mapper imports what it maps, and
	// importing sms/twilio would put a vendor's transport into the import graph
	// of the package every handler already depends on.
	//
	// None of the messages names the number. Which recipient refused is in the
	// request the caller already has, and a phone number in an error message is a
	// phone number in a log aggregator.
	case errors.Is(err, sms.ErrRecipientOptedOut):
		return ErrRecipientOptedOut, "recipient has opted out of messages from this sender", true
	case errors.Is(err, sms.ErrUnverifiedRecipient):
		return ErrRecipientUnverified, "messaging is not fully provisioned for this deployment", true
	case errors.Is(err, sms.ErrInvalidRecipient):
		return ErrValidatingRequestInput, "invalid recipient phone number", true
	// The message does not say which types are accepted: the header the client sent
	// is its own, and the accepted one is in the API's document.
	case errors.Is(err, encoding.ErrUnsupportedContentType):
		return ErrUnsupportedMediaType, "unsupported content type", true
	case errors.Is(err, platformerrors.ErrNilInputParameter),
		errors.Is(err, platformerrors.ErrEmptyInputParameter),
		errors.Is(err, platformerrors.ErrInvalidIDProvided),
		errors.Is(err, platformerrors.ErrEmptyInputProvided),
		errors.Is(err, platformerrors.ErrUnrecognizedInputValue):
		return ErrValidatingRequestInput, "invalid input", true
	// Last, so that a sentinel joined to a context error answers for itself: the
	// more specific of the two is the one that says what to do.
	case errors.Is(err, context.Canceled):
		return ErrRequestCanceled, "request canceled", true
	case errors.Is(err, context.DeadlineExceeded):
		return ErrRequestTimedOut, "request timed out", true
	default:
		return "", "", false
	}
}
