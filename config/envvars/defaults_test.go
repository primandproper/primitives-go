package envvars

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/internal/duration"

	"github.com/shoenig/test"
)

// The types below mirror the fixture's configuration structs by name, standing
// in for the values a generator's main package passes as Options.Defaults: it
// imports the configuration package it describes, which a test of this
// package cannot.

type APIServiceConfig struct {
	Server    *mirroredServer
	Name      string
	Analytics mirroredAnalytics
}

func (c APIServiceConfig) WithDefaults() APIServiceConfig {
	if c.Name == "" {
		c.Name = "api"
	}

	return c
}

type mirroredAnalytics struct {
	Posthog mirroredPosthog
}

type mirroredPosthog struct {
	APIKey string
}

func (c mirroredPosthog) WithDefaults() mirroredPosthog {
	c.APIKey = "phc_default"

	return c
}

type mirroredServer struct {
	HTTPPort int
}

func (c mirroredServer) WithDefaults() mirroredServer {
	c.HTTPPort = 9000

	return c
}

func TestCollect_RuntimeDefaults(T *testing.T) {
	T.Parallel()

	collect := func(t *testing.T) map[string]Variable {
		t.Helper()

		opts := fixtureOptions()
		opts.Defaults = []any{APIServiceConfig{}}

		return collectFixture(t, opts)
	}

	T.Run("states a default WithDefaults supplies", func(t *testing.T) {
		t.Parallel()

		name := collect(t)["APP_NAME"]

		test.True(t, name.HasDefault)
		test.EqOp(t, "api", name.Default)
	})

	T.Run("reaches a nested struct's own WithDefaults", func(t *testing.T) {
		t.Parallel()

		key := collect(t)["APP_ANALYTICS_POSTHOG_API_KEY"]

		test.True(t, key.HasDefault)
		test.EqOp(t, "phc_default", key.Default)
	})

	T.Run("a tag default wins over a WithDefaults one", func(t *testing.T) {
		t.Parallel()

		// Reached through a nil pointer, which is walked as its zero value.
		test.EqOp(t, "8000", collect(t)["APP_SERVER_HTTP_PORT"].Default)
	})

	T.Run("a field nothing defaults still has none", func(t *testing.T) {
		t.Parallel()

		test.False(t, collect(t)["APP_INLINE_TOKEN"].HasDefault)
	})
}

type durations struct {
	Explicit *time.Duration
	Unset    *time.Duration
	Labels   map[string]string
	Hosts    []string
	Timeout  time.Duration
	Off      bool
}

func (d durations) WithDefaults() durations {
	zero := time.Duration(0)

	d.Explicit = &zero
	d.Labels = map[string]string{"b": "2", "a": "1"}
	d.Hosts = []string{"x", "y"}
	d.Timeout = 90 * time.Minute

	return d
}

type configDurations struct {
	Grace *duration.Duration
	TTL   duration.Duration
}

func (d configDurations) WithDefaults() configDurations {
	d.TTL = duration.Duration(2 * time.Hour)
	d.Grace = new(duration.Duration(0))

	return d
}

func TestRuntimeDefaults(T *testing.T) {
	T.Parallel()

	T.Run("spells values the way the environment sets them", func(t *testing.T) {
		t.Parallel()

		got := runtimeDefaults([]any{durations{}})

		test.Eq(t, map[string]string{
			"durations.Explicit": "0s",
			"durations.Labels":   "a:1,b:2",
			"durations.Hosts":    "x,y",
			"durations.Timeout":  "1h30m",
		}, got)
	})

	// Every duration in this module's configs is a config.Duration, and its
	// String keeps the zero units; the environment reads both spellings, and
	// the short one is the one a person writes.
	T.Run("spells a config duration as a time.Duration", func(t *testing.T) {
		t.Parallel()

		got := runtimeDefaults([]any{configDurations{}})

		test.Eq(t, map[string]string{
			"configDurations.TTL":   "2h",
			"configDurations.Grace": "0s",
		}, got)
	})

	T.Run("ignores a value that is not a struct", func(t *testing.T) {
		t.Parallel()

		test.MapEmpty(t, runtimeDefaults([]any{"nope", nil}))
	})

	T.Run("leaves the value it was given alone", func(t *testing.T) {
		t.Parallel()

		value := &durations{}
		runtimeDefaults([]any{value})

		test.Eq(t, &durations{}, value)
	})
}

func TestFormatDuration(t *testing.T) {
	t.Parallel()

	for d, want := range map[time.Duration]string{
		time.Hour:               "1h",
		5 * time.Minute:         "5m",
		30 * time.Second:        "30s",
		time.Hour + time.Second: "1h0m1s",
		1500 * time.Millisecond: "1.5s",
		0:                       "0s",
	} {
		test.EqOp(t, want, formatDuration(d))
	}
}
