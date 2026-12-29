package idempotency

import (
	"time"

	"github.com/primandproper/primitives-go/v3/cache"
	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

const (
	// DefaultTTL is how long a completed record is replayable for.
	DefaultTTL = 24 * time.Hour
	// DefaultInFlightTTL bounds how long a claim survives without being
	// completed. It must exceed the worst-case duration of the work being
	// guarded — see the package documentation on choosing it.
	DefaultInFlightTTL = 2 * time.Minute
	// DefaultMaxKeyLength is the longest key accepted, matching the limit
	// Stripe publishes for the same header.
	DefaultMaxKeyLength = 255
	// DefaultKeyPrefix namespaces both the store and lock keys, so an
	// idempotency key cannot collide with an unrelated entry in a cache or
	// locker shared with something else.
	DefaultKeyPrefix = "idempotency:"
	// DefaultRecordVersion is the version a Manager stamps on its records when
	// WithRecordVersion is not supplied.
	DefaultRecordVersion = 1

	// serviceName names the loggers, spans, and metrics this package emits.
	serviceName = "idempotency"

	// detachedTimeout bounds the commit and the release. Both run after the
	// work, on a context detached from the request's cancellation, because a
	// client that disconnected mid-work has already had its effect and is
	// owed the record of it. Detached is not unbounded: a store that hangs
	// must not pin the request's goroutine on its way out.
	detachedTimeout = 5 * time.Second
)

// State is the lifecycle stage of a record.
type State uint8

const (
	// StateInFlight marks a claim: work has started and has not reported back.
	StateInFlight State = iota + 1
	// StateCompleted marks a finished result that is safe to replay.
	StateCompleted
)

// StoreFailurePolicy decides what happens when the record store or the locker
// cannot be reached. It is the most consequential setting in this package,
// because the two answers fail in opposite directions.
type StoreFailurePolicy uint8

const (
	// FailClosed refuses the request when the store is unreachable, with an
	// error satisfying errors.Is(err, ErrStoreUnavailable). The default, and
	// the right answer whenever the guarded work costs money: a brief outage
	// becomes downtime rather than duplicate charges.
	FailClosed StoreFailurePolicy = iota
	// FailOpen runs the work anyway, trading the guarantee for availability.
	// Appropriate only where a duplicate effect is cheaper than a rejection.
	//
	// It covers every way the guard can be unavailable: a store that cannot be
	// read, a claim that cannot be written, and a locker that cannot be
	// acquired. In the last two the work runs unguarded — no claim, so nothing
	// to record into — and its result is returned without a replay record. A
	// request whose own context is already done is refused rather than run,
	// since that is a disconnect, not an outage.
	FailOpen
)

type (
	// Record is what the store holds for a key. It is written twice per
	// execution: once to claim the key, once to record the outcome.
	//
	// T must be a concrete struct with exported fields — see the package
	// documentation on what the store can round-trip.
	Record[T any] struct {
		// CreatedAt is when this revision of the record was written.
		CreatedAt time.Time
		// Value is the recorded result, set only once State is
		// StateCompleted.
		Value *T
		// Fingerprint identifies the request this key was used for, so a
		// second, different request under the same key can be detected.
		Fingerprint Fingerprint
		// ClaimID identifies the execution that owns the claim. Only its owner
		// may complete or release it, which is what stops an execution that
		// outlived its claim from overwriting whoever re-claimed the key.
		ClaimID string
		// Version is the record shape this was written with.
		Version int
		// State is the lifecycle stage.
		State State
	}

	// Result is the outcome of Do.
	Result[T any] struct {
		// Value is the result of the work, whether it just ran or was
		// replayed.
		Value *T
		// Replayed reports whether Value came from a stored record rather
		// than from running the work.
		Replayed bool
	}

	// Manager runs work at most once per key.
	//
	// It is a concrete type rather than an interface: there is one
	// implementation, and the seams worth swapping — the store and the locker
	// — are already interfaces with their own mocks.
	Manager[T any] struct {
		store  cache.Cache[Record[T]]
		locker distributedlock.ScopedLocker
		o11y   observability.Observer
		clock  clock.Clock

		requestCounter       metrics.Int64Counter
		claimLostCounter     metrics.Int64Counter
		recordFailureCounter metrics.Int64Counter
		storeErrorCounter    metrics.Int64Counter
		staleRecordCounter   metrics.Int64Counter
		latencyHist          metrics.Float64Histogram

		tracerProvider  tracing.Provider
		metricsProvider metrics.Provider

		recordable func(*T) bool

		keyPrefix          string
		closing            teardown.Once
		ttl                time.Duration
		inFlightTTL        time.Duration
		maxKeyLength       int
		recordVersion      int
		storeFailurePolicy StoreFailurePolicy
		ownsStore          bool
	}
)
