package observability

import (
	"context"
	"net"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingcfg "github.com/primandproper/primitives-go/v3/observability/logging/config"
	profilingcfg "github.com/primandproper/primitives-go/v3/observability/profiling/config"
	"github.com/primandproper/primitives-go/v3/observability/profiling/pprof"
	tracingcfg "github.com/primandproper/primitives-go/v3/observability/tracing/config"
	"github.com/primandproper/primitives-go/v3/observability/tracing/oteltrace"
	"github.com/primandproper/primitives-go/v3/pointer"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Logging: loggingcfg.Config{
				ServiceName: t.Name(),
			},
			Tracing: tracingcfg.Config{
				ServiceName:               t.Name(),
				SpanCollectionProbability: pointer.To(1.0),
				Provider:                  tracingcfg.ProviderOtel,
				Otel: &oteltrace.Config{
					CollectorEndpoint: "0.0.0.0",
				},
			},
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("propagates invalid sub-config error", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		// An unknown logging provider is invalid; root validation must surface it
		// rather than silently passing (the pointer-receiver/value-field trap).
		cfg := &Config{
			Logging: loggingcfg.Config{Provider: "not-a-logger"},
			Tracing: tracingcfg.Config{
				ServiceName:               t.Name(),
				SpanCollectionProbability: pointer.To(1.0),
				Provider:                  tracingcfg.ProviderOtel,
				Otel: &oteltrace.Config{
					CollectorEndpoint: "0.0.0.0",
				},
			},
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})
}

// stoppableLogger records the lines it is given until it is shut down, and drops
// them afterwards, as a logger whose exporter has stopped does.
type stoppableLogger struct {
	*recordingLogger
	lines   []string
	stopped bool
	// timeLeft is how long its Shutdown was given.
	timeLeft time.Duration
}

func (l *stoppableLogger) WithValue(string, any) logging.Logger { return l }

func (l *stoppableLogger) Info(line string) {
	if !l.stopped {
		l.lines = append(l.lines, line)
	}
}

func (l *stoppableLogger) Shutdown(ctx context.Context) error {
	l.stopped = true
	if deadline, ok := ctx.Deadline(); ok {
		l.timeLeft = time.Until(deadline)
	}

	return ctx.Err()
}

// busyProfiler does not stop until its context is done, as a pprof server with a
// long CPU profile in progress does not.
type busyProfiler struct{}

func (busyProfiler) Shutdown(ctx context.Context) error {
	<-ctx.Done()

	return ctx.Err()
}

// freePort returns a loopback port nothing was listening on a moment ago.
func freePort(t *testing.T) uint16 {
	t.Helper()

	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	must.NoError(t, err)
	must.NoError(t, listener.Close())

	return uint16(listener.Addr().(*net.TCPAddr).Port)
}

func TestPillars_Shutdown(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{}

		pillars, err := cfg.NewPillars(ctx)
		must.NoError(t, err)
		must.NotNil(t, pillars)

		test.NoError(t, pillars.Shutdown(ctx))
	})

	T.Run("keeps what the profiler logs while stopping", func(t *testing.T) {
		t.Parallel()

		logger := &stoppableLogger{recordingLogger: newRecordingLogger()}

		profiler, err := pprof.NewProfilingProvider(t.Context(), &pprof.Config{Port: freePort(t)}, pprof.WithLogger(logger))
		must.NoError(t, err)

		must.NoError(t, (&Pillars{Logger: logger, Profiler: profiler}).Shutdown(t.Context()))

		test.True(t, slices.Contains(logger.lines, "stopped pprof server"), test.Sprintf("got %q", logger.lines))
		test.True(t, logger.stopped)
	})

	for name, tc := range map[string]struct {
		timeout, reserved time.Duration
	}{
		"a slow pillar leaves the logger a quarter of a short deadline": {timeout: 4 * time.Second, reserved: time.Second},
		"a slow pillar leaves the logger five seconds of a long one":    {timeout: time.Minute, reserved: 5 * time.Second},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
				defer cancel()

				logger := &stoppableLogger{recordingLogger: newRecordingLogger()}
				err := (&Pillars{Logger: logger, Profiler: busyProfiler{}}).Shutdown(ctx)

				test.ErrorIs(t, err, context.DeadlineExceeded)
				test.StrContains(t, err.Error(), "shutting down profiler")
				test.StrNotContains(t, err.Error(), "shutting down logger")
				test.True(t, logger.stopped)
				test.EqOp(t, tc.reserved, logger.timeLeft)
			})
		})
	}

	T.Run("a logger with nothing to flush takes no time from the others", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()

			start := time.Now()
			err := (&Pillars{Logger: newRecordingLogger(), Profiler: busyProfiler{}}).Shutdown(ctx)

			test.ErrorIs(t, err, context.DeadlineExceeded)
			test.EqOp(t, 4*time.Second, time.Since(start))
		})
	})

	T.Run("safe on empty Pillars", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, (&Pillars{}).Shutdown(t.Context()))
	})
}

func TestConfig_NewPillars(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{}

		pillars, err := cfg.NewPillars(ctx)
		must.NoError(t, err)
		must.NotNil(t, pillars)
		test.NotNil(t, pillars.Logger)
		test.NotNil(t, pillars.TracerProvider)
		test.NotNil(t, pillars.MetricsProvider)
		test.NotNil(t, pillars.Profiler)
	})

	T.Run("the pprof profiler is already listening", func(t *testing.T) {
		t.Parallel()

		port := freePort(t)
		cfg := &Config{Profiling: profilingcfg.Config{
			Provider: profilingcfg.ProviderPprof,
			Pprof:    &pprof.Config{Port: port},
		}}

		pillars, err := cfg.NewPillars(t.Context())
		must.NoError(t, err)

		conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
		must.NoError(t, err)
		must.NoError(t, conn.Close())

		must.NoError(t, pillars.Shutdown(t.Context()))
	})
}
