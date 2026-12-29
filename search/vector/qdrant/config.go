package qdrant

import (
	"context"
	"net/url"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/errors"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Config configures the qdrant-backed vectorsearch.Index. The provider speaks REST,
// so BaseURL must point at the qdrant HTTP endpoint (default port 6333), not the
// gRPC port. Metric defaults to DefaultMetric and Timeout, which bounds each
// request, to DefaultTimeout.
type Config struct {
	BaseURL   string                      `env:"BASE_URL"  json:"baseURL,omitempty"   yaml:"baseURL,omitempty"`
	APIKey    config.Secret               `env:"API_KEY"   json:"apiKey,omitzero"     yaml:"apiKey,omitempty"`
	Metric    vectorsearch.DistanceMetric `env:"METRIC"    json:"metric,omitempty"    yaml:"metric,omitempty"`
	Timeout   config.Duration             `env:"TIMEOUT"   json:"timeout,omitempty"   yaml:"timeout,omitempty"`
	Dimension int                         `env:"DIMENSION" json:"dimension,omitempty" yaml:"dimension,omitempty"`
}

const (
	// DefaultMetric is the Metric of a config that names none.
	DefaultMetric = vectorsearch.DistanceCosine
	// DefaultTimeout is the Timeout of a config that leaves it unset.
	DefaultTimeout = 30 * time.Second
)

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
// It never modifies cfg.
func (cfg Config) WithDefaults() Config {
	if cfg.Metric == "" {
		cfg.Metric = DefaultMetric
	}

	if cfg.Timeout == 0 {
		cfg.Timeout = config.Duration(DefaultTimeout)
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied. A negative
// Timeout is an error rather than a request to fall back on the default.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	if cfg == nil {
		return errors.ErrNilInputParameter
	}

	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Timeout, validation.Min(time.Duration(1))),
		validation.Field(&resolved.BaseURL, validation.Required, validation.By(func(value any) error {
			s, ok := value.(string)
			if !ok {
				return errors.New("base URL must be a string")
			}
			if _, parseErr := url.Parse(s); parseErr != nil {
				return parseErr
			}
			return nil
		})),
		validation.Field(&resolved.Dimension, validation.Required, validation.Min(1)),
		validation.Field(&resolved.Metric, validation.In(
			vectorsearch.DistanceCosine,
			vectorsearch.DistanceDotProduct,
			vectorsearch.DistanceEuclidean,
		)),
	)
}
