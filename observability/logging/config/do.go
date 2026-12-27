package loggingcfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/observability/logging"

	"github.com/samber/do/v2"
)

// RegisterLogger registers a logging.Logger with the injector, built with opts.
func RegisterLogger(i do.Injector, opts ...Option) {
	do.Provide(i, func(i do.Injector) (logging.Logger, error) {
		return NewLogger(
			do.MustInvoke[context.Context](i),
			do.MustInvoke[*Config](i),
			opts...,
		)
	})
}
