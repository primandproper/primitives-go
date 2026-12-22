package posthog

import (
	"testing"
	"time"

	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestNewOptions(T *testing.T) {
	T.Parallel()

	T.Run("no options leaves every field unset", func(t *testing.T) {
		t.Parallel()

		o := newOptions(nil)

		must.NotNil(t, o)
		test.Nil(t, o.logger)
		test.Nil(t, o.tracerProvider)
		test.Nil(t, o.metricsProvider)
	})

	T.Run("skips nil options", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{nil, WithLogger(loggingnoop.NewLogger()), nil})

		must.NotNil(t, o)
		test.NotNil(t, o.logger)
	})

	T.Run("applies every option", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{
			WithLogger(loggingnoop.NewLogger()),
			WithTracerProvider(tracingnoop.NewTracerProvider()),
			WithMetricsProvider(metricsnoop.NewMetricsProvider()),
		})

		must.NotNil(t, o)
		test.NotNil(t, o.logger)
		test.NotNil(t, o.tracerProvider)
		test.NotNil(t, o.metricsProvider)
	})
}

func TestWithLogger(T *testing.T) {
	T.Parallel()

	T.Run("sets the logger", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithLogger(loggingnoop.NewLogger())})

		must.NotNil(t, o)
		test.NotNil(t, o.logger)
	})

	T.Run("last option wins", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithLogger(loggingnoop.NewLogger()), WithLogger(nil)})

		must.NotNil(t, o)
		test.Nil(t, o.logger)
	})
}

func TestWithTracerProvider(T *testing.T) {
	T.Parallel()

	T.Run("sets the tracer provider", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithTracerProvider(tracingnoop.NewTracerProvider())})

		must.NotNil(t, o)
		test.NotNil(t, o.tracerProvider)
	})

	T.Run("last option wins", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithTracerProvider(tracingnoop.NewTracerProvider()), WithTracerProvider(nil)})

		must.NotNil(t, o)
		test.Nil(t, o.tracerProvider)
	})
}

func TestWithMetricsProvider(T *testing.T) {
	T.Parallel()

	T.Run("sets the metrics provider", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithMetricsProvider(metricsnoop.NewMetricsProvider())})

		must.NotNil(t, o)
		test.NotNil(t, o.metricsProvider)
	})

	T.Run("last option wins", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithMetricsProvider(metricsnoop.NewMetricsProvider()), WithMetricsProvider(nil)})

		must.NotNil(t, o)
		test.Nil(t, o.metricsProvider)
	})
}

func TestWithEndpoint(T *testing.T) {
	T.Parallel()

	T.Run("sets the endpoint", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithEndpoint("https://eu.posthog.com")})

		must.NotNil(t, o)
		test.EqOp(t, "https://eu.posthog.com", o.endpoint)
	})

	T.Run("last option wins", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithEndpoint("https://eu.posthog.com"), WithEndpoint("https://posthog.example.com")})

		must.NotNil(t, o)
		test.EqOp(t, "https://posthog.example.com", o.endpoint)
	})
}

func TestWithFlushInterval(T *testing.T) {
	T.Parallel()

	T.Run("unset leaves the field nil", func(t *testing.T) {
		t.Parallel()

		o := newOptions(nil)

		must.NotNil(t, o)
		test.Nil(t, o.flushInterval)
	})

	T.Run("sets the interval", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithFlushInterval(time.Minute)})

		must.NotNil(t, o)
		must.NotNil(t, o.flushInterval)
		test.EqOp(t, time.Minute, *o.flushInterval)
	})

	T.Run("last option wins", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithFlushInterval(time.Minute), WithFlushInterval(time.Second)})

		must.NotNil(t, o)
		must.NotNil(t, o.flushInterval)
		test.EqOp(t, time.Second, *o.flushInterval)
	})
}

func TestWithBatchSize(T *testing.T) {
	T.Parallel()

	T.Run("unset leaves the field nil", func(t *testing.T) {
		t.Parallel()

		o := newOptions(nil)

		must.NotNil(t, o)
		test.Nil(t, o.batchSize)
	})

	T.Run("sets the size", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithBatchSize(10)})

		must.NotNil(t, o)
		must.NotNil(t, o.batchSize)
		test.EqOp(t, 10, *o.batchSize)
	})

	T.Run("last option wins", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithBatchSize(10), WithBatchSize(20)})

		must.NotNil(t, o)
		must.NotNil(t, o.batchSize)
		test.EqOp(t, 20, *o.batchSize)
	})
}
