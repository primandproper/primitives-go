package pgvector

import (
	"context"

	"github.com/primandproper/primitives-go/v3/errors"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Config configures the pgvector-backed vectorsearch.Index.
//
// Dimension must match the embedding dimension produced by the upstream model and
// is checked against the table's vector(<Dimension>) column at construction.
//
// MetadataColumn is the JSONB column used to store the per-vector payload (the
// generic T type). It defaults to DefaultMetadataColumn and must be a bare
// identifier. Metric defaults to DefaultMetric.
type Config struct {
	MetadataColumn string                      `env:"METADATA_COLUMN" json:"metadataColumn,omitempty" yaml:"metadataColumn,omitempty"`
	Metric         vectorsearch.DistanceMetric `env:"METRIC"          json:"metric,omitempty"         yaml:"metric,omitempty"`
	Dimension      int                         `env:"DIMENSION"       json:"dimension,omitempty"      yaml:"dimension,omitempty"`
}

const (
	// DefaultMetadataColumn is the MetadataColumn of a config that names none.
	DefaultMetadataColumn = "metadata"
	// DefaultMetric is the Metric of a config that names none.
	DefaultMetric = vectorsearch.DistanceCosine
)

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
// It never modifies cfg.
func (cfg Config) WithDefaults() Config {
	if cfg.MetadataColumn == "" {
		cfg.MetadataColumn = DefaultMetadataColumn
	}

	if cfg.Metric == "" {
		cfg.Metric = DefaultMetric
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	if cfg == nil {
		return errors.ErrNilInputParameter
	}

	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Dimension, validation.Required, validation.Min(1)),
		validation.Field(&resolved.Metric, validation.In(
			vectorsearch.DistanceCosine,
			vectorsearch.DistanceDotProduct,
			vectorsearch.DistanceEuclidean,
		)),
	)
}
