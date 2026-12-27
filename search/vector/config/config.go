// Package vectorsearchcfg selects and builds a vector search index from
// configuration: pgvector, Qdrant, or noop.
//
// Only pgvector needs the database.Client NewIndex takes — it stores vectors in
// the service's own Postgres rather than in a separate system — so every other
// provider is passed nil. The embedding dimension is part of the selected
// provider's config and is not negotiable after the fact: it has to match
// whatever produced the vectors being written.
package vectorsearchcfg

import (
	"context"
	"strings"

	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/errors"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"
	"github.com/primandproper/primitives-go/v3/search/vector/noop"
	"github.com/primandproper/primitives-go/v3/search/vector/pgvector"
	"github.com/primandproper/primitives-go/v3/search/vector/qdrant"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// PGvectorProvider selects the pgvector-backed vectorsearch.Index implementation.
	PGvectorProvider = "pgvector"
	// QdrantProvider selects the Qdrant-backed vectorsearch.Index implementation.
	QdrantProvider = "qdrant"
)

// Config dispatches to a vectorsearch provider implementation.
type Config struct {
	_              struct{}                  `json:"-"       yaml:"-"`
	Pgvector       *pgvector.Config          `env:",init"    envPrefix:"PGVECTOR_"        json:"pgvector,omitempty"            yaml:"pgvector,omitempty"`
	Qdrant         *qdrant.Config            `env:",init"    envPrefix:"QDRANT_"          json:"qdrant,omitempty"              yaml:"qdrant,omitempty"`
	Provider       string                    `env:"PROVIDER" json:"provider,omitempty"    yaml:"provider,omitempty"`
	CircuitBreaker circuitbreakingcfg.Config `env:",init"    envPrefix:"CIRCUIT_BREAKER_" json:"circuitBreakerConfig,omitzero" yaml:"circuitBreakerConfig,omitempty"`
}

// ProviderNoop indexes and searches nothing. It must be selected deliberately —
// an unset or typo'd provider is an error, because an index that quietly accepts
// every write and returns no hits looks like an empty corpus.
const ProviderNoop = "noop"

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default,
// in its circuit breaker and in whichever provider sub-configs are present. It
// never modifies cfg: a present sub-config is copied before it is defaulted, so
// the copy shares no pointer with cfg that it has written through. An absent
// sub-config stays absent.
func (cfg Config) WithDefaults() Config {
	if cfg.Pgvector != nil {
		pgvectorCfg := cfg.Pgvector.WithDefaults()
		cfg.Pgvector = &pgvectorCfg
	}

	if cfg.Qdrant != nil {
		qdrantCfg := cfg.Qdrant.WithDefaults()
		cfg.Qdrant = &qdrantCfg
	}

	cfg.CircuitBreaker = cfg.CircuitBreaker.WithDefaults()

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied. Provider is
// read canonicalized (trim + lowercase) so validation matches the same
// normalization NewIndex dispatches on; cfg itself is not rewritten.
//
// The sub-config for a provider that was not selected is skipped rather than
// merely unguarded: ozzo validates any non-nil pointer to a Validatable once a
// field's rules have run, and `env:",init"` leaves every sub-config non-nil. A
// validation.When guard alone stops the Required rule and nothing else, so both
// providers' dimensions and endpoints were required at once and no config could
// load.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()
	resolved.Provider = strings.TrimSpace(strings.ToLower(resolved.Provider))

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Provider, validation.Required, validation.In(PGvectorProvider, QdrantProvider, ProviderNoop)),
		validation.Field(&resolved.Pgvector, validation.Skip.When(resolved.Provider != PGvectorProvider), validation.Required),
		validation.Field(&resolved.Qdrant, validation.Skip.When(resolved.Provider != QdrantProvider), validation.Required),
	)
}

// NewIndex builds a vectorsearch.Index for the configured provider. The db
// argument is required only when Provider is PGvectorProvider; pass nil otherwise.
// An unknown or empty provider is an error; the noop index is reachable by
// naming it, matching the search/text dispatch convention.
//
// The pgvector provider creates no table: see pgvector.Schema for the DDL, and
// WithPgvectorOptions to have it run at construction instead.
func NewIndex[T any](
	ctx context.Context,
	cfg *Config,
	db database.Client,
	indexName string,
	opts ...Option,
) (vectorsearch.Index[T], error) {
	o := newOptions(opts)
	logger, tracerProvider, metricsProvider := o.logger, o.tracerProvider, o.metricsProvider

	if cfg == nil {
		return nil, vectorsearch.ErrNilConfig
	}

	// Everything below reads the defaulted copy; the caller's config, and the
	// provider sub-configs it points at, are never written to.
	resolved := cfg.WithDefaults()

	if err := resolved.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating vector search config")
	}

	circuitBreaker, err := circuitbreakingcfg.NewCircuitBreaker(ctx, &resolved.CircuitBreaker, circuitbreakingcfg.WithLogger(logger), circuitbreakingcfg.WithMetricsProvider(metricsProvider))
	if err != nil {
		return nil, errors.Wrap(err, "initializing vector search circuit breaker")
	}

	switch strings.TrimSpace(strings.ToLower(resolved.Provider)) {
	case PGvectorProvider:
		index, indexErr := pgvector.NewIndexManager[T](ctx, resolved.Pgvector, db, indexName, circuitBreaker, append([]pgvector.Option{pgvector.WithLogger(logger), pgvector.WithTracerProvider(tracerProvider), pgvector.WithMetricsProvider(metricsProvider)}, o.pgvector...)...)
		if indexErr != nil {
			return nil, indexErr
		}

		return index, nil
	case QdrantProvider:
		index, indexErr := qdrant.NewIndexManager[T](ctx, resolved.Qdrant, indexName, circuitBreaker, qdrant.WithLogger(logger), qdrant.WithTracerProvider(tracerProvider), qdrant.WithMetricsProvider(metricsProvider))
		if indexErr != nil {
			return nil, indexErr
		}

		return index, nil
	case ProviderNoop:
		return noop.NewIndexManager[T](), nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "vector search provider %q", cfg.Provider)
	}
}
