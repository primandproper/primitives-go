package jobscfg

import (
	"context"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/jobs"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func noopRun(context.Context) error { return nil }

func TestJobConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("accepts an interval job", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Interval: config.Duration(time.Minute)}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("accepts a scheduled job", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Schedule: "0 3 * * *", Timeout: config.Duration(time.Minute), LeaseTTL: config.Duration(time.Hour)}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("ignores a disabled job", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Disabled: true, Schedule: "not a cron spec", Interval: config.Duration(-time.Second)}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("rejects both an interval and a schedule", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Schedule: "@hourly", Interval: config.Duration(time.Minute)}

		test.ErrorIs(t, cfg.ValidateWithContext(t.Context()), jobs.ErrInvalidJob)
	})

	T.Run("rejects neither an interval nor a schedule", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{}

		test.ErrorIs(t, cfg.ValidateWithContext(t.Context()), jobs.ErrInvalidJob)
	})

	T.Run("validates the zero value, which is a job that runs", func(t *testing.T) {
		t.Parallel()

		// A job nobody switched off is on, so a zero value is a running job with
		// no schedule, and that is refused rather than skipped.
		var cfg JobConfig

		test.ErrorIs(t, cfg.ValidateWithContext(t.Context()), jobs.ErrInvalidJob)
	})

	T.Run("rejects an unparseable schedule", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Schedule: "every tuesday"}

		test.ErrorIs(t, cfg.ValidateWithContext(t.Context()), jobs.ErrInvalidCronSpec)
	})

	T.Run("rejects a sub-second interval", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Interval: config.Duration(time.Millisecond)}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("rejects a negative interval", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Interval: config.Duration(-time.Minute)}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("rejects a negative timeout", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Interval: config.Duration(time.Minute), Timeout: config.Duration(-time.Second)}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("rejects a sub-second lease", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Interval: config.Duration(time.Minute), LeaseTTL: config.Duration(time.Millisecond)}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("rejects a lease shorter than the interval", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Interval: config.Duration(time.Minute), LeaseTTL: config.Duration(59 * time.Second)}
		test.Error(t, cfg.ValidateWithContext(t.Context()))

		cfg.LeaseTTL = cfg.Interval
		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("rejects a negative lease", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Interval: config.Duration(time.Minute), LeaseTTL: config.Duration(-time.Minute)}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})
}

func TestJobConfig_Job(T *testing.T) {
	T.Parallel()

	T.Run("renders an interval job", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{
			Interval:   config.Duration(time.Minute),
			Timeout:    config.Duration(10 * time.Second),
			LeaseTTL:   config.Duration(2 * time.Minute),
			RunOnStart: true,
		}

		job, err := cfg.Job("sweep", noopRun)
		must.NoError(t, err)

		test.EqOp(t, "sweep", job.Name)
		test.NotNil(t, job.Run)
		test.Nil(t, job.Schedule)
		test.EqOp(t, time.Minute, job.Interval)
		test.EqOp(t, 10*time.Second, job.Timeout)
		test.EqOp(t, 2*time.Minute, job.LeaseTTL)
		test.True(t, job.RunOnStart)
	})

	T.Run("renders a scheduled job", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Schedule: "0 3 * * *"}

		job, err := cfg.Job("nightly", noopRun)
		must.NoError(t, err)

		must.NotNil(t, job.Schedule)
		test.EqOp(t, time.Duration(0), job.Interval)

		from := time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC)
		test.EqOp(t, time.Date(2026, 3, 8, 3, 0, 0, 0, time.UTC), job.Schedule.Next(from).UTC())
	})

	T.Run("renders a job the scheduler accepts", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Schedule: "@hourly"}

		job, err := cfg.Job("hourly", noopRun)
		must.NoError(t, err)

		s, err := NewScheduler(t.Context(), schedulerConfig(), nil)
		must.NoError(t, err)

		test.NoError(t, s.Register(job))
	})

	T.Run("rejects an unparseable schedule", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Schedule: "every tuesday"}

		_, err := cfg.Job("broken", noopRun)
		test.ErrorIs(t, err, jobs.ErrInvalidCronSpec)
	})

	T.Run("rejects a nil config", func(t *testing.T) {
		t.Parallel()

		var cfg *JobConfig

		_, err := cfg.Job("nothing", noopRun)
		test.ErrorIs(t, err, errors.ErrNilInputParameter)
	})

	T.Run("rejects a nil function", func(t *testing.T) {
		t.Parallel()

		cfg := &JobConfig{Interval: config.Duration(time.Minute)}

		_, err := cfg.Job("nothing", nil)
		test.ErrorIs(t, err, errors.ErrNilInputParameter)
	})
}
