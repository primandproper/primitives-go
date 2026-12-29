package circuitbreakingcfg

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
)

const (
	testMinimumSamples = 4
	testOpenDuration   = 30 * time.Second
)

// breakerCounts is what a breaker under test has recorded.
type breakerCounts struct {
	// onAdd, when set, is called for every measurement.
	onAdd                  func()
	tripped, failed, reset atomic.Int64
}

func (c *breakerCounts) provider() metrics.Provider {
	byName := map[string]*atomic.Int64{
		TrippedCounterName: &c.tripped,
		FailedCounterName:  &c.failed,
		ResetCounterName:   &c.reset,
	}

	return &metricsmock.ProviderMock{
		NewInt64CounterFunc: func(name string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
			total := byName[name]

			return &metricsmock.Int64CounterMock{
				AddFunc: func(_ context.Context, incr int64, _ ...metric.AddOption) {
					total.Add(incr)
					if c.onAdd != nil {
						c.onAdd()
					}
				},
			}, nil
		},
	}
}

func (c *breakerCounts) expect(t *testing.T, tripped, failed, reset int64) {
	t.Helper()

	test.EqOp(t, tripped, c.tripped.Load(), test.Sprint("tripped"))
	test.EqOp(t, failed, c.failed.Load(), test.Sprint("failed"))
	test.EqOp(t, reset, c.reset.Load(), test.Sprint("reset"))
}

// newTestBreaker trips at half of four outcomes and stays open for
// testOpenDuration.
func newTestBreaker(t *testing.T) (circuitbreaking.CircuitBreaker, *breakerCounts) {
	t.Helper()

	counts := &breakerCounts{}

	cb, err := NewCircuitBreaker(t.Context(), &Config{
		Name:                   t.Name(),
		ErrorRate:              50,
		MinimumSampleThreshold: testMinimumSamples,
		OpenDuration:           config.Duration(testOpenDuration),
	}, WithMetricsProvider(counts.provider()))
	must.NoError(t, err)

	return cb, counts
}

// trip fails cb until it opens.
func trip(t *testing.T, cb circuitbreaking.CircuitBreaker) {
	t.Helper()

	for range testMinimumSamples {
		must.True(t, cb.CanProceed())
		cb.Failed()
	}

	must.True(t, cb.CannotProceed())
}

// Each subtest runs in a synctest bubble, so the open duration passes without
// anyone waiting for it.
func TestCircuitBreaker_States(T *testing.T) {
	T.Parallel()

	T.Run("failures below the sample threshold do not trip it", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)

			for range testMinimumSamples - 1 {
				cb.Failed()
			}

			test.False(t, cb.CannotProceed())
			counts.expect(t, 0, testMinimumSamples-1, 0)
		})
	})

	T.Run("an error rate below the threshold does not trip it", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)

			cb.Succeeded()
			cb.Succeeded()
			cb.Succeeded()
			cb.Failed()

			test.True(t, cb.CanProceed())
			counts.expect(t, 0, 1, 0)
		})
	})

	T.Run("an error rate at the threshold trips it once", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)

			cb.Succeeded()
			cb.Succeeded()
			cb.Failed()
			test.True(t, cb.CanProceed())
			cb.Failed()

			test.True(t, cb.CannotProceed())
			test.False(t, cb.CanProceed())
			counts.expect(t, 1, 2, 0)
		})
	})

	T.Run("a failure reported while it is open is counted and is not another trip", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)
			trip(t, cb)

			cb.Failed()

			counts.expect(t, 1, testMinimumSamples+1, 0)
		})
	})

	T.Run("failures older than the window are forgotten", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)

			for range testMinimumSamples - 1 {
				cb.Failed()
			}
			time.Sleep(samplingWindow + time.Second)
			cb.Failed()

			test.True(t, cb.CanProceed())
			counts.expect(t, 0, testMinimumSamples, 0)
		})
	})

	T.Run("it refuses until the open duration has passed, then admits one trial", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, _ := newTestBreaker(t)
			trip(t, cb)

			time.Sleep(testOpenDuration - time.Nanosecond)
			test.True(t, cb.CannotProceed())

			time.Sleep(time.Nanosecond)
			test.False(t, cb.CannotProceed())
			test.True(t, cb.CannotProceed())
		})
	})

	T.Run("a successful trial closes it", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)
			trip(t, cb)

			time.Sleep(testOpenDuration)
			must.True(t, cb.CanProceed())
			cb.Succeeded()

			test.True(t, cb.CanProceed())
			test.True(t, cb.CanProceed())
			counts.expect(t, 1, testMinimumSamples, 1)
		})
	})

	T.Run("a failed trial opens it for another open duration", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)
			trip(t, cb)

			time.Sleep(testOpenDuration)
			must.True(t, cb.CanProceed())
			cb.Failed()

			time.Sleep(testOpenDuration - time.Nanosecond)
			test.False(t, cb.CanProceed())
			counts.expect(t, 2, testMinimumSamples+1, 0)

			time.Sleep(time.Nanosecond)
			test.True(t, cb.CanProceed())
		})
	})

	T.Run("a trial that never reports is replaced", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)
			trip(t, cb)

			time.Sleep(testOpenDuration)
			must.True(t, cb.CanProceed()) // and nothing is ever reported

			time.Sleep(2 * testOpenDuration)
			test.False(t, cb.CanProceed())
			counts.expect(t, 1, testMinimumSamples, 0) // exactly twice is not yet too long

			time.Sleep(time.Nanosecond)
			test.False(t, cb.CanProceed())
			counts.expect(t, 2, testMinimumSamples, 0)

			time.Sleep(testOpenDuration)
			must.True(t, cb.CanProceed())
			// The new trial is timed from its own start, not the lost one's.
			test.False(t, cb.CanProceed())
			counts.expect(t, 2, testMinimumSamples, 0)

			cb.Succeeded()
			test.True(t, cb.CanProceed())
			counts.expect(t, 2, testMinimumSamples, 1)
		})
	})

	T.Run("a late success from a trial that was given up on closes it", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)
			trip(t, cb)

			time.Sleep(testOpenDuration)
			must.True(t, cb.CanProceed())
			time.Sleep(2*testOpenDuration + time.Nanosecond)
			must.False(t, cb.CanProceed())
			counts.expect(t, 2, testMinimumSamples, 0)

			cb.Succeeded()

			test.True(t, cb.CanProceed())
			test.True(t, cb.CanProceed())
			counts.expect(t, 2, testMinimumSamples, 1)
		})
	})

	T.Run("a late failure from a trial that was given up on leaves it open", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)
			trip(t, cb)

			time.Sleep(testOpenDuration)
			must.True(t, cb.CanProceed())
			time.Sleep(2*testOpenDuration + time.Nanosecond)
			must.False(t, cb.CanProceed())

			cb.Failed()
			// The trial has reported, so a success after it is some other call's.
			cb.Succeeded()

			test.False(t, cb.CanProceed())
			counts.expect(t, 2, testMinimumSamples+1, 0)
		})
	})

	T.Run("a success reported while it is open, with no trial given up on, does not close it", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)
			trip(t, cb)

			// A call admitted before the trip.
			cb.Succeeded()

			test.False(t, cb.CanProceed())
			counts.expect(t, 1, testMinimumSamples, 0)
		})
	})

	T.Run("it closes however slow its successful calls are", func(t *testing.T) {
		t.Parallel()

		// Multiples of testOpenDuration.
		for _, multiple := range []float64{0.5, 1.5, 1.9, 2.1, 2.5, 2.9, 3.2, 4, 4.9, 5.5, 7.5} {
			callDuration := time.Duration(multiple * float64(testOpenDuration))

			t.Run(callDuration.String(), func(t *testing.T) {
				t.Parallel()

				synctest.Test(t, func(t *testing.T) {
					cb, counts := newTestBreaker(t)
					trip(t, cb)

					for range 600 {
						time.Sleep(time.Second)
						if counts.reset.Load() > 0 {
							break
						}
						if cb.CanProceed() {
							go func() {
								time.Sleep(callDuration)
								cb.Succeeded()
							}()
						}
					}

					test.EqOp(t, 1, counts.reset.Load())

					// A bubble may not end with calls still in flight. This comes after
					// the check because, with nobody polling, any trial can finish.
					time.Sleep(callDuration)
				})
			})
		}
	})

	T.Run("polling a half-open breaker does not wedge it", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, _ := newTestBreaker(t)
			trip(t, cb)

			admitted := 0
			for range 20 {
				time.Sleep(testOpenDuration)
				if cb.CanProceed() {
					admitted++
				}
			}

			test.Greater(t, 1, admitted)
		})
	})

	T.Run("telemetry outlives the constructor's context", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			counts := &breakerCounts{}
			ctx, cancel := context.WithCancel(t.Context())

			cb, err := NewCircuitBreaker(ctx, &Config{MinimumSampleThreshold: 1}, WithMetricsProvider(counts.provider()))
			must.NoError(t, err)
			cancel()

			cb.Failed()

			counts.expect(t, 1, 1, 0)
		})
	})

	T.Run("telemetry may consult the breaker", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)
			counts.onAdd = func() { cb.CanProceed() }

			trip(t, cb)

			counts.expect(t, 1, testMinimumSamples, 0)
		})
	})
}

func TestCircuitBreaker_ConcurrentTrial(T *testing.T) {
	T.Parallel()

	T.Run("one of many callers is admitted when it half-opens", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			cb, counts := newTestBreaker(t)
			trip(t, cb)
			time.Sleep(testOpenDuration)

			var admitted atomic.Int64
			for range 50 {
				go func() {
					if cb.CanProceed() {
						admitted.Add(1)
					}
				}()
			}
			synctest.Wait()

			test.EqOp(t, 1, admitted.Load())
			counts.expect(t, 1, testMinimumSamples, 0)
		})
	})
}
