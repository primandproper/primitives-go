package grpc

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"google.golang.org/grpc/codes"
)

// GRPCErrorMapper maps domain errors to gRPC codes. ok=false means no match.
type GRPCErrorMapper interface {
	Map(err error) (code codes.Code, ok bool)
}

var (
	domainMappers   []GRPCErrorMapper
	domainMappersMu sync.RWMutex
)

// RegisterGRPCErrorMapper registers a domain-specific error mapper, which
// MapToGRPC consults after PlatformMapper and in registration order.
//
// A package that owns sentinels declares the mapper — dataprivacy.GRPCMapper and
// its three counterparts in this module are the pattern — and the composition
// root registers it. For this module's four that is one call, errormappers.Register,
// which service.Register makes for a service built from a service.Config and a
// service assembled by hand makes itself; this function is what a consumer calls
// for a mapper of its own. Doing it from an init function is a consumer's choice
// to make and not this module's, because a mapper that installs itself by being
// linked in is a side effect nothing downstream can opt out of.
func RegisterGRPCErrorMapper(m GRPCErrorMapper) {
	domainMappersMu.Lock()
	defer domainMappersMu.Unlock()
	domainMappers = append(domainMappers, m)
}

// PrepareAndLogGRPCStatus derives the gRPC code via MapToGRPC, then logs, traces,
// and returns a status error. defaultCode is the fallback for an error no mapper
// claims.
//
// This is the spelling a handler holding an observability.Operation wants:
// observability's function of the same name takes the code it is handed and
// cannot map, because this package imports it and the reverse edge is a cycle.
// Logger and Span are on Operation so that reaching this one costs nothing:
//
//	grpcerrors.PrepareAndLogGRPCStatus(err, op.Logger(), op.Span(), codes.Internal, "doing the thing")
//
// What comes back is still the error that went in. The chain is intact under a
// status, not rendered into one, so UnaryErrorEncodingInterceptor has a chain to
// map and, with WithPeerDetail, to encode, and then a client's errors.Is matches
// the sentinel a handler returned. See
// observability.GRPCStatusError for what that costs and why the message is the
// description rather than the chain.
//
// The code is a default in a second sense too: the interceptor re-runs MapToGRPC
// over the chain this preserves, so a mapper registered after a handler guessed
// still wins. The message follows ClientSafeMessage — a registered client-safe
// sentinel's own words outrank the description, since the sentinel is more
// specific and was registered precisely to be quoted.
func PrepareAndLogGRPCStatus(err error, logger logging.Logger, span tracing.Span, defaultCode codes.Code, descriptionFmt string, descriptionArgs ...any) error {
	if err == nil {
		return nil
	}

	logging.Helper()

	code := MapToGRPC(err, defaultCode)
	description := fmt.Sprintf(descriptionFmt, descriptionArgs...)

	return observability.GRPCStatusError(
		observability.PrepareAndLogError(err, logger, span, "%s", description),
		code,
		clientMessage(code, err, description),
	)
}

// MapToGRPC returns the appropriate gRPC code for known sentinel errors.
// It tries PlatformMapper first, then each registered domain mapper, then the
// context errors.
// Use std errors.Is for matching. Returns defaultCode if no match.
func MapToGRPC(err error, defaultCode codes.Code) codes.Code {
	if err == nil {
		return codes.OK
	}
	if c, ok := PlatformMapper.Map(err); ok {
		return c
	}
	domainMappersMu.RLock()
	mappers := domainMappers
	domainMappersMu.RUnlock()
	for _, mapper := range mappers {
		if c, ok := mapper.Map(err); ok {
			return c
		}
	}
	if c, ok := mapContextError(err); ok {
		return c
	}
	return defaultCode
}

// mapContextError maps context.Canceled and context.DeadlineExceeded. It runs
// after every mapper, so that a sentinel joined to a context error answers for
// itself, whether the sentinel is the platform's or a registered domain's: the
// more specific of the two is the one that says what to do.
func mapContextError(err error) (code codes.Code, ok bool) {
	switch {
	case errors.Is(err, context.Canceled):
		return codes.Canceled, true
	case errors.Is(err, context.DeadlineExceeded):
		return codes.DeadlineExceeded, true
	default:
		return codes.Unknown, false
	}
}
