package jobs_test

import (
	"context"
	"database/sql"
	"sync/atomic"
	"testing"
	"time"

	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	pglock "github.com/primandproper/primitives-go/v3/distributedlock/postgres"
	redislock "github.com/primandproper/primitives-go/v3/distributedlock/redis"
	"github.com/primandproper/primitives-go/v3/jobs"
	"github.com/primandproper/primitives-go/v3/testutils/containers/pgtest"
	"github.com/primandproper/primitives-go/v3/testutils/containers/redistest"

	"github.com/redis/go-redis/v9"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/shoenig/test/wait"
)

// rawClient is the part of a database client the postgres locker uses.
type rawClient struct {
	database.Client

	db *sql.DB
}

var _ database.RawAccess = (*rawClient)(nil)

func (c *rawClient) WriteDB() *sql.DB { return c.db }
func (c *rawClient) ReadDB() *sql.DB  { return c.db }

// runTwice runs a calendar job and an interval job through locker until each has
// run twice, and then closes the scheduler. Every claim lapses in two seconds.
func runTwice(t *testing.T, locker distributedlock.Locker) {
	t.Helper()

	scheduler, err := jobs.NewScheduler(t.Context(),
		&jobs.SchedulerConfig{DefaultLeaseTTL: config.Duration(time.Second)}, locker)
	must.NoError(t, err)

	calendar, periodic := make(chan struct{}, 64), make(chan struct{}, 64)

	signal := func(ran chan<- struct{}) func(context.Context) error {
		return func(context.Context) error {
			ran <- struct{}{}

			return nil
		}
	}

	must.NoError(t, scheduler.Register(
		jobs.Job{Name: "calendar", Schedule: jobs.MustCron("@every 1s"), Run: signal(calendar)},
		jobs.Job{Name: "periodic", Interval: time.Second, Run: signal(periodic)},
	))

	go scheduler.Run()

	for range 2 {
		recv(t, calendar, "the calendar job")
		recv(t, periodic, "the interval job")
	}

	must.NoError(t, scheduler.Close(context.Background()))
}

func TestScheduler_Redis_Container(T *testing.T) {
	T.Parallel()

	address := redistest.Address(T, redistest.Start(T))

	locker, err := redislock.NewRedisLocker(&redislock.Config{Addresses: []string{address}}, cbnoop.NewCircuitBreaker())
	must.NoError(T, err)
	T.Cleanup(func() { _ = locker.Close() })

	runTwice(T, locker)

	direct := redis.NewClient(&redis.Options{Addr: address})
	T.Cleanup(func() { _ = direct.Close() })

	// Every slot is a new key, so anything a claim left behind would pile up.
	must.Wait(T, wait.InitialSuccess(
		wait.BoolFunc(func() bool {
			left, sizeErr := direct.DBSize(T.Context()).Result()

			return sizeErr == nil && left == 0
		}),
		wait.Timeout(waitFor),
		wait.Gap(50*time.Millisecond),
	))
}

func TestScheduler_Postgres_Container(T *testing.T) {
	T.Parallel()

	pgtest.Run(T, func(_ context.Context, pg *pgtest.Instance) {
		locker, err := pglock.NewPostgresLocker(&pglock.Config{}, &rawClient{db: pg.DB}, cbnoop.NewCircuitBreaker())
		must.NoError(T, err)
		T.Cleanup(func() { _ = locker.Close() })

		runTwice(T, locker)

		// The claims outlive the scheduler on one connection, and give it back
		// without the locker being closed.
		test.EqOp(T, 1, pg.DB.Stats().InUse)
		must.Wait(T, wait.InitialSuccess(
			wait.BoolFunc(func() bool { return pg.DB.Stats().InUse == 0 }),
			wait.Timeout(waitFor),
			wait.Gap(50*time.Millisecond),
		))
	}, pgtest.WithMaxOpenConns(16))
}

// TestScheduler_Postgres_SharedPool_Container runs a job whose outstanding claims
// far outnumber the pool that the locker shares with the application.
func TestScheduler_Postgres_SharedPool_Container(T *testing.T) {
	T.Parallel()

	const (
		poolSize = 7
		interval = 250 * time.Millisecond
		runFor   = 5 * time.Second
	)

	pgtest.Run(T, func(ctx context.Context, pg *pgtest.Instance) {
		locker, err := pglock.NewPostgresLocker(&pglock.Config{}, &rawClient{db: pg.DB}, cbnoop.NewCircuitBreaker())
		must.NoError(T, err)
		T.Cleanup(func() { _ = locker.Close() })

		scheduler, err := jobs.NewScheduler(ctx, &jobs.SchedulerConfig{}, locker)
		must.NoError(T, err)

		var runs atomic.Int64
		must.NoError(T, scheduler.Register(jobs.Job{
			Name:     "frequent",
			Interval: interval,
			Run: func(context.Context) error {
				runs.Add(1)

				return nil
			},
		}))

		go scheduler.Run()

		for started := time.Now(); time.Since(started) < runFor; time.Sleep(50 * time.Millisecond) {
			queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, err = pg.DB.ExecContext(queryCtx, "SELECT 1")
			cancel()
			must.NoError(T, err)
		}

		// No claim has lapsed yet: the default lease is a minute.
		test.Greater(T, int64(poolSize), runs.Load())
		test.EqOp(T, 1, pg.DB.Stats().InUse)
		must.NoError(T, scheduler.Close(context.Background()))
	}, pgtest.WithMaxOpenConns(poolSize))
}
