package observability

import (
	loggingcfg "github.com/primandproper/primitives-go/v3/observability/logging/config"
)

// PillarsOption configures how NewPillars, and RegisterPillars through it,
// assembles the pillars.
type PillarsOption func(*pillarsOptions)

type pillarsOptions struct {
	logger []loggingcfg.Option
}

func newPillarsOptions(opts []PillarsOption) *pillarsOptions {
	o := &pillarsOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	return o
}

// WithLoggerOptions passes opts to loggingcfg.NewLogger when the logger is
// built. Given more than once, the options accumulate in order.
func WithLoggerOptions(opts ...loggingcfg.Option) PillarsOption {
	return func(o *pillarsOptions) { o.logger = append(o.logger, opts...) }
}
