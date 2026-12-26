package idempotencycfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/idempotency"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/samber/do/v2"
)

// RegisterManager registers an *idempotency.Manager[T] with the injector. It
// is generic because a Manager stores results of one concrete type; each
// result type the application replays is registered separately.
//
// Prerequisites: *Config must be registered in the injector before the Manager
// is invoked. A database.Client is only required when the config's lock
// provider is postgres — which is what NewManager documents, and what this
// used to contradict by invoking one unconditionally: a redis-locked container
// that had registered no database panicked at build.
//
// The Manager owns its record store. The container does not close it, so
// whoever shuts the container down calls the Manager's Close.
func RegisterManager[T any](i do.Injector) {
	do.Provide(i, func(i do.Injector) (*idempotency.Manager[T], error) {
		pillars, err := observability.InvokePillars(i)
		if err != nil {
			return nil, err
		}

		cfg := do.MustInvoke[*Config](i)

		var db database.Client
		if cfg.Lock.RequiresDatabase() {
			client, clientErr := do.Invoke[database.Client](i)
			if clientErr != nil {
				return nil, clientErr
			}
			db = client
		}

		return NewManager[T](
			do.MustInvoke[context.Context](i),
			cfg,
			db,
			WithPillars(pillars),
		)
	})
}
