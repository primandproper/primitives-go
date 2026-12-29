package launchdarkly

import (
	"net/http"
	"testing"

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

func TestWithOffline(T *testing.T) {
	T.Parallel()

	T.Run("sets offline mode", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithOffline()})

		must.NotNil(t, o)
		test.True(t, o.offline)
	})

	T.Run("builds an empty data source with events off", func(t *testing.T) {
		t.Parallel()

		cfg, err := newOptions([]Option{WithOffline()}).ldConfig(http.DefaultClient)
		must.NoError(t, err)
		// Not the SDK's offline mode, which reports every evaluation as an
		// error: an empty data source, with events off.
		test.False(t, cfg.Offline)
		test.NotNil(t, cfg.DataSource)
		test.NotNil(t, cfg.Events)
	})
}

func TestWithFlagFiles(T *testing.T) {
	T.Parallel()

	T.Run("sets the paths", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithFlagFiles("a.json", "b.yaml")})

		must.NotNil(t, o)
		test.True(t, o.useFlagFiles)
		test.Eq(t, []string{"a.json", "b.yaml"}, o.flagFiles)
	})

	T.Run("a later call replaces the paths", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{WithFlagFiles("a.json"), WithFlagFiles("b.yaml")})

		must.NotNil(t, o)
		test.Eq(t, []string{"b.yaml"}, o.flagFiles)
	})

	T.Run("does not alias the caller's slice", func(t *testing.T) {
		t.Parallel()

		paths := []string{"a.json"}
		o := newOptions([]Option{WithFlagFiles(paths...)})
		paths[0] = "changed.json"

		test.Eq(t, []string{"a.json"}, o.flagFiles)
	})

	T.Run("builds a file data source with events off", func(t *testing.T) {
		t.Parallel()

		cfg, err := newOptions([]Option{WithFlagFiles("a.json")}).ldConfig(http.DefaultClient)
		must.NoError(t, err)
		test.False(t, cfg.Offline)
		test.NotNil(t, cfg.DataSource)
		test.NotNil(t, cfg.Events)
	})

	T.Run("no paths is an error", func(t *testing.T) {
		t.Parallel()

		_, err := newOptions([]Option{WithFlagFiles()}).ldConfig(http.DefaultClient)
		test.ErrorIs(t, err, ErrNoFlagFiles)
	})
}

func TestOptions_ldConfig(T *testing.T) {
	T.Parallel()

	T.Run("no data source option leaves the SDK's default", func(t *testing.T) {
		t.Parallel()

		cfg, err := newOptions(nil).ldConfig(http.DefaultClient)
		must.NoError(t, err)
		test.False(t, cfg.Offline)
		test.Nil(t, cfg.DataSource)
		test.Nil(t, cfg.Events)
		test.NotNil(t, cfg.HTTP)
	})

	for _, tc := range []struct {
		name string
		opts []Option
	}{
		{name: "offline and flag files", opts: []Option{WithOffline(), WithFlagFiles("a.json")}},
		{name: "offline and a test data source", opts: []Option{WithOffline(), withDataSource(&fakeLaunchDarklyDataSourceBuilder{})}},
		{name: "flag files and a test data source", opts: []Option{WithFlagFiles("a.json"), withDataSource(&fakeLaunchDarklyDataSourceBuilder{})}},
	} {
		T.Run(tc.name+" conflict", func(t *testing.T) {
			t.Parallel()

			_, err := newOptions(tc.opts).ldConfig(http.DefaultClient)
			test.ErrorIs(t, err, ErrConflictingDataSources)
		})
	}
}
