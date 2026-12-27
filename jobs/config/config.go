/*
Package jobscfg assembles the jobs package from environment configuration: a
Pool bound to a messagequeue consumer, and a Scheduler holding its periodic
executions under a distributed lock.

The two are configured independently — most services run one or the other —
so each has its own config type and builder rather than one struct with an
unused half.

JobConfig is the third, and the one a service has several of: one scheduled
job's schedule, timeout and lease, rendered by JobConfig.Job into the jobs.Job
a Scheduler registers.
*/
package jobscfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/database"
	distributedlockcfg "github.com/primandproper/primitives-go/v3/distributedlock/config"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/jobs"
	messagequeuecfg "github.com/primandproper/primitives-go/v3/messagequeue/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// PoolConfig assembles a jobs.Pool from environment configuration.
type PoolConfig struct {
	_ struct{} `json:"-" yaml:"-"`

	// Queue configures the consumer the Pool reads from. It has to name one:
	// the noop consumer delivers nothing — right for tests, wrong for
	// production — so it is selected deliberately rather than fallen back to.
	Queue messagequeuecfg.Config `env:",init" envPrefix:"QUEUE_" json:"queue,omitzero" yaml:"queue,omitempty"`

	// Pool carries the worker pool's own knobs.
	Pool jobs.PoolConfig `env:",init" json:"pool,omitzero" yaml:"pool,omitempty"`
}

var _ validation.ValidatableWithContext = (*PoolConfig)(nil)

// WithDefaults returns a copy of cfg with the worker pool's and the queue's
// defaults applied.
// It never modifies cfg.
func (cfg PoolConfig) WithDefaults() PoolConfig {
	cfg.Pool = cfg.Pool.WithDefaults()
	cfg.Queue = cfg.Queue.WithDefaults()

	return cfg
}

// ValidateWithContext validates a PoolConfig struct.
//
// The nested config is validated through a validation.By closure because ozzo
// dereferences a struct-value field before checking ValidatableWithContext, so
// it would otherwise be skipped.
//
// It validates cfg with its defaults applied.
func (cfg *PoolConfig) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Pool, validation.By(func(any) error {
			return resolved.Pool.ValidateWithContext(ctx)
		})),
	)
}

// NewPool builds a Pool from configuration, including the consumer it reads
// from. The Pool owns the provider behind that consumer, and closes it, and with
// it the broker client, when its Run returns.
//
// Explicit options run after the config-derived ones, so a caller can still
// override anything.
func NewPool(
	ctx context.Context,
	cfg *PoolConfig,
	handler jobs.Handler,
	opts ...Option,
) (*jobs.Pool, error) {
	o := newOptions(opts)
	logger, tracerProvider, metricsProvider := o.logger, o.tracerProvider, o.metricsProvider

	if cfg == nil {
		return nil, errors.ErrNilInputParameter
	}

	// Everything below reads the defaulted copy; the caller's config is never
	// written.
	resolved := cfg.WithDefaults()

	if err := resolved.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating jobs pool config")
	}

	provider, err := messagequeuecfg.NewConsumerProvider(ctx, &resolved.Queue,
		messagequeuecfg.WithLogger(logger),
		messagequeuecfg.WithTracerProvider(tracerProvider),
		messagequeuecfg.WithMetricsProvider(metricsProvider))
	if err != nil {
		return nil, errors.Wrap(err, "building jobs consumer provider")
	}

	base := []jobs.PoolOption{jobs.WithPoolOwnedProvider()}
	if logger != nil {
		base = append(base, jobs.WithPoolLogger(logger))
	}
	if tracerProvider != nil {
		base = append(base, jobs.WithPoolTracerProvider(tracerProvider))
	}
	if metricsProvider != nil {
		base = append(base, jobs.WithPoolMetricsProvider(metricsProvider))
	}

	pool, err := jobs.NewPool(ctx, &resolved.Pool, provider, handler, append(base, o.pool...)...)
	if err != nil {
		// No Pool took ownership, and the caller never sees the provider.
		provider.Close()

		return nil, err
	}

	return pool, nil
}

// SchedulerConfig assembles a jobs.Scheduler from environment configuration.
type SchedulerConfig struct {
	_ struct{} `json:"-" yaml:"-"`

	// Scheduler carries the scheduler's own knobs.
	Scheduler jobs.SchedulerConfig `env:",init" json:"scheduler,omitzero" yaml:"scheduler,omitempty"`

	// Lock configures the locker that keeps a job's execution on one replica
	// per tick. It has no safe default — the noop provider acquires
	// unconditionally, which leaves every replica running every job while
	// looking configured.
	Lock distributedlockcfg.Config `env:",init" envPrefix:"LOCK_" json:"lock,omitzero" yaml:"lock,omitempty"`
}

var _ validation.ValidatableWithContext = (*SchedulerConfig)(nil)

// WithDefaults returns a copy of cfg with the scheduler's and the locker's
// defaults applied. It never modifies cfg.
func (cfg SchedulerConfig) WithDefaults() SchedulerConfig {
	cfg.Scheduler = cfg.Scheduler.WithDefaults()
	cfg.Lock = cfg.Lock.WithDefaults()

	return cfg
}

// ValidateWithContext validates a SchedulerConfig struct.
//
// The nested config is validated through a validation.By closure because ozzo
// dereferences a struct-value field before checking ValidatableWithContext, so
// it would otherwise be skipped.
//
// It validates cfg with its defaults applied.
func (cfg *SchedulerConfig) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Scheduler, validation.By(func(any) error {
			return resolved.Scheduler.ValidateWithContext(ctx)
		})),
		validation.Field(&resolved.Lock, validation.By(func(any) error {
			return resolved.Lock.ValidateWithContext(ctx)
		})),
	)
}

// NewScheduler builds a Scheduler from configuration, including the locker it
// leases job executions under.
//
// db is required only when the lock provider is postgres; pass nil otherwise.
//
// Explicit options run after the config-derived ones, so a caller can still
// override anything.
func NewScheduler(
	ctx context.Context,
	cfg *SchedulerConfig,
	db database.Client,
	opts ...Option,
) (*jobs.Scheduler, error) {
	o := newOptions(opts)
	logger, tracerProvider, metricsProvider := o.logger, o.tracerProvider, o.metricsProvider

	if cfg == nil {
		return nil, errors.ErrNilInputParameter
	}

	// Everything below reads the defaulted copy; the caller's config is never
	// written.
	resolved := cfg.WithDefaults()

	if err := resolved.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating jobs scheduler config")
	}

	locker, err := distributedlockcfg.NewLocker(ctx, &resolved.Lock, db,
		distributedlockcfg.WithLogger(logger),
		distributedlockcfg.WithTracerProvider(tracerProvider),
		distributedlockcfg.WithMetricsProvider(metricsProvider))
	if err != nil {
		return nil, errors.Wrap(err, "building jobs scheduler locker")
	}

	var base []jobs.SchedulerOption
	if logger != nil {
		base = append(base, jobs.WithSchedulerLogger(logger))
	}
	if tracerProvider != nil {
		base = append(base, jobs.WithSchedulerTracerProvider(tracerProvider))
	}
	if metricsProvider != nil {
		base = append(base, jobs.WithSchedulerMetricsProvider(metricsProvider))
	}

	return jobs.NewScheduler(ctx, &resolved.Scheduler, locker, append(base, o.scheduler...)...)
}
