package http

import (
	"context"
	"errors"
	"sync"
)

// HTTPErrorMapper maps domain errors to (ErrorCode, message). ok=false means no match.
type HTTPErrorMapper interface {
	Map(err error) (code ErrorCode, msg string, ok bool)
}

var (
	domainMappers   []HTTPErrorMapper
	domainMappersMu sync.RWMutex
)

// RegisterHTTPErrorMapper registers a domain-specific error mapper, which
// ToAPIError consults after PlatformMapper and in registration order.
//
// A package that owns sentinels declares the mapper — dataprivacy.HTTPMapper and
// its three counterparts in this module are the pattern — and the composition
// root registers it. For this module's four that is one call, errormappers.Register,
// which service.Register makes for a service built from a service.Config and a
// service assembled by hand makes itself; this function is what a consumer calls
// for a mapper of its own. Doing it from an init function is a consumer's choice
// to make and not this module's, because a mapper that installs itself by being
// linked in is a side effect nothing downstream can opt out of.
func RegisterHTTPErrorMapper(m HTTPErrorMapper) {
	domainMappersMu.Lock()
	defer domainMappersMu.Unlock()
	domainMappers = append(domainMappers, m)
}

// ToAPIError maps known sentinel errors to ErrorCode and a safe user-facing message.
// It tries PlatformMapper first, then each registered domain mapper, then the
// context errors.
// Returns (code, message). Unknown errors fall back to the neutral ErrNothingSpecific and
// "an error occurred" — never a domain-specific code (e.g. a payment panic must not report "database").
func ToAPIError(err error) (code ErrorCode, msg string) {
	if err == nil {
		return ErrNothingSpecific, ""
	}
	if c, m, ok := PlatformMapper.Map(err); ok {
		return c, m
	}
	domainMappersMu.RLock()
	mappers := domainMappers
	domainMappersMu.RUnlock()
	for _, mapper := range mappers {
		if c, m, ok := mapper.Map(err); ok {
			return c, m
		}
	}
	if c, m, ok := mapContextError(err); ok {
		return c, m
	}
	return ErrNothingSpecific, "an error occurred"
}

// mapContextError maps context.Canceled and context.DeadlineExceeded. It runs
// after every mapper, so that a sentinel joined to a context error answers for
// itself, whether the sentinel is the platform's or a registered domain's: the
// more specific of the two is the one that says what to do.
func mapContextError(err error) (code ErrorCode, msg string, ok bool) {
	switch {
	case errors.Is(err, context.Canceled):
		return ErrRequestCanceled, "request canceled", true
	case errors.Is(err, context.DeadlineExceeded):
		return ErrRequestTimedOut, "request timed out", true
	default:
		return "", "", false
	}
}
