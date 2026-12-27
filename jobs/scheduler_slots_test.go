package jobs

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
)

func TestNextFire(T *testing.T) {
	T.Parallel()

	const interval = 10 * time.Second

	previous := time.Date(2026, 3, 7, 12, 0, 9, 0, time.UTC)

	// now is given relative to previous, and so is want.
	for name, tc := range map[string]struct{ now, want time.Duration }{
		"right after the previous fire":              {now: time.Millisecond, want: interval},
		"woken slightly early for the previous fire": {now: -time.Millisecond, want: interval},
		"exactly due": {now: interval, want: interval},
		"late":        {now: interval + time.Second, want: interval},
		"several fires passed, and only the latest is kept":    {now: 3*interval + time.Second, want: 3 * interval},
		"the clock was set back, and the wait stays in bounds": {now: -time.Hour, want: -time.Hour},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, previous.Add(tc.want), nextFire(previous, previous.Add(tc.now), interval))
		})
	}
}

func TestSlotStart(T *testing.T) {
	T.Parallel()

	T.Run("counts from the Unix epoch", func(t *testing.T) {
		t.Parallel()

		// Seven days does not divide the distance from year one to 1970, which is
		// what time.Time.Truncate would count from. The epoch was a Thursday.
		const week = 7 * 24 * time.Hour

		got := slotStart(time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC), week)

		test.EqOp(t, time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC), got.UTC())
	})

	T.Run("names the same slot in every zone", func(t *testing.T) {
		t.Parallel()

		at := time.Date(2026, 3, 7, 12, 0, 9, 0, time.UTC)
		elsewhere := at.In(time.FixedZone("elsewhere", 5*60*60+30*60))

		test.EqOp(t, "2026-03-07T12:00:00Z", slotName(slotStart(at, time.Minute)))
		test.EqOp(t, "2026-03-07T12:00:00Z", slotName(slotStart(elsewhere, time.Minute)))
	})
}

func TestScheduler_leaseTTL(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		job, fallback, window, want time.Duration
		instant                     bool
	}{
		"the job's own wins":                     {job: 2 * time.Hour, window: time.Hour, want: 2 * time.Hour},
		"derived from a long slot":               {window: time.Hour, want: time.Hour + time.Minute},
		"derived from a short slot":              {fallback: time.Second, window: 10 * time.Second, want: 20 * time.Second},
		"never less than the configured one":     {fallback: 5 * time.Minute, window: 10 * time.Second, want: 5 * time.Minute},
		"a schedule with no next fire to reach":  {want: DefaultLeaseTTL},
		"a fire time needs only the margin":      {fallback: time.Second, window: 24 * time.Hour, instant: true, want: time.Minute},
		"a frequent fire time needs less of one": {fallback: time.Second, window: 10 * time.Second, instant: true, want: 10 * time.Second},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			scheduler := &Scheduler{cfg: SchedulerConfig{DefaultLeaseTTL: config.Duration(tc.fallback)}.WithDefaults()}

			test.EqOp(t, tc.want, scheduler.leaseTTL(&Job{LeaseTTL: tc.job}, slot{window: tc.window, instant: tc.instant}))
		})
	}
}
