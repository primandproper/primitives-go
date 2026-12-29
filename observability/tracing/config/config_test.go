package tracingcfg

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/tracing/cloudtrace"
	"github.com/primandproper/primitives-go/v3/observability/tracing/oteltrace"
	"github.com/primandproper/primitives-go/v3/pointer"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/trace"
)

func TestConfig_NewTracerProvider(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		tracerProvider, err := cfg.NewTracerProvider(
			t.Context(),
		)

		test.NoError(t, err)
		test.NotNil(t, tracerProvider)
	})

	T.Run("with otel provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:                  ProviderOtel,
			ServiceName:               t.Name(),
			SpanCollectionProbability: pointer.To(1.0),
			Otel: &oteltrace.Config{
				CollectorEndpoint: "localhost:4317",
				Insecure:          true,
			},
		}

		tracerProvider, err := cfg.NewTracerProvider(
			t.Context(),
		)

		test.NoError(t, err)
		test.NotNil(t, tracerProvider)
	})
}

// TestConfig_NewTracerProvider_CloudTrace covers the cloudtrace branch.
// It must not run in parallel because it sets GOOGLE_APPLICATION_CREDENTIALS.
func TestConfig_NewTracerProvider_CloudTrace(t *testing.T) {
	dir := t.TempDir()
	credPath := filepath.Join(dir, "creds.json")
	must.NoError(t, os.WriteFile(credPath, []byte(`{"type":"authorized_user","client_id":"x","client_secret":"y","refresh_token":"z"}`), 0o600))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credPath)

	cfg := &Config{
		Provider:                  ProviderCloudTrace,
		ServiceName:               t.Name(),
		SpanCollectionProbability: pointer.To(1.0),
		CloudTrace: &cloudtrace.Config{
			ProjectID: "fake-project",
		},
	}

	tracerProvider, err := cfg.NewTracerProvider(
		t.Context(),
	)

	must.NoError(t, err)
	test.NotNil(t, tracerProvider)
}

// TestConfig_NewTracerProvider_FollowsParent holds both providers to their
// caller's sampling decision.
// It must not run in parallel because it sets GOOGLE_APPLICATION_CREDENTIALS.
func TestConfig_NewTracerProvider_FollowsParent(t *testing.T) {
	credPath := filepath.Join(t.TempDir(), "creds.json")
	must.NoError(t, os.WriteFile(credPath, []byte(`{"type":"authorized_user","client_id":"x","client_secret":"y","refresh_token":"z"}`), 0o600))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credPath)

	for _, cfg := range []Config{
		{Provider: ProviderOtel, Otel: &oteltrace.Config{CollectorEndpoint: "localhost:4317", Insecure: true}},
		{Provider: ProviderCloudTrace, CloudTrace: &cloudtrace.Config{ProjectID: "fake-project"}},
	} {
		for _, tc := range []struct {
			probability float64
			flags       trace.TraceFlags
		}{
			{probability: 0.01, flags: trace.FlagsSampled},
			{probability: 1, flags: 0},
		} {
			cfg.ServiceName = t.Name()
			cfg.SpanCollectionProbability = &tc.probability

			provider, err := cfg.NewTracerProvider(t.Context())
			must.NoError(t, err)

			parent := trace.NewSpanContext(trace.SpanContextConfig{
				// All ones, which any probability below 1 refuses.
				TraceID:    trace.TraceID(bytes.Repeat([]byte{0xff}, 16)),
				SpanID:     trace.SpanID{1},
				TraceFlags: tc.flags,
				Remote:     true,
			})

			// Never ended, so there is nothing to export.
			_, span := provider.Tracer(t.Name()).Start(trace.ContextWithRemoteSpanContext(t.Context(), parent), "child")
			test.EqOp(t, tc.flags.IsSampled(), span.SpanContext().IsSampled(), test.Sprintf("provider %s", cfg.Provider))
			test.EqOp(t, parent.TraceID(), span.SpanContext().TraceID())

			test.NoError(t, provider.Shutdown(t.Context()))
		}
	}
}

// TestConfig_NewTracerProvider_CloudTraceError covers the cloudtrace error branch.
// It must not run in parallel because it sets GOOGLE_APPLICATION_CREDENTIALS.
func TestConfig_NewTracerProvider_CloudTraceError(t *testing.T) {
	dir := t.TempDir()
	credPath := filepath.Join(dir, "nonexistent.json")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credPath)

	cfg := &Config{
		Provider:                  ProviderCloudTrace,
		ServiceName:               t.Name(),
		SpanCollectionProbability: pointer.To(1.0),
		CloudTrace: &cloudtrace.Config{
			ProjectID: "fake-project",
		},
	}

	tracerProvider, err := cfg.NewTracerProvider(
		t.Context(),
	)

	test.Error(t, err)
	test.Nil(t, tracerProvider)
}

// TestConfig_NewTracerProvider_OtelError covers the otelgrpc error branch.
func TestConfig_NewTracerProvider_OtelError(T *testing.T) {
	T.Parallel()

	T.Run("with invalid otel endpoint", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:                  ProviderOtel,
			ServiceName:               t.Name(),
			SpanCollectionProbability: pointer.To(1.0),
			Otel: &oteltrace.Config{
				// Control character in endpoint causes URL parse failure inside otlptracegrpc.
				CollectorEndpoint: "\x00bad",
			},
		}

		tracerProvider, err := cfg.NewTracerProvider(t.Context())
		test.Error(t, err)
		test.Nil(t, tracerProvider)
	})
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:                  ProviderOtel,
			ServiceName:               t.Name(),
			SpanCollectionProbability: pointer.To(1.0),
			Otel: &oteltrace.Config{
				CollectorEndpoint: t.Name(),
			},
		}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with cloudtrace provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:                  ProviderCloudTrace,
			ServiceName:               t.Name(),
			SpanCollectionProbability: pointer.To(1.0),
			CloudTrace: &cloudtrace.Config{
				ProjectID: t.Name(),
			},
		}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("missing required service name", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:                  ProviderOtel,
			SpanCollectionProbability: pointer.To(1.0),
			Otel: &oteltrace.Config{
				CollectorEndpoint: t.Name(),
			},
		}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("a real provider needs a probability", func(t *testing.T) {
		t.Parallel()

		for _, cfg := range []*Config{
			{Provider: ProviderOtel, ServiceName: t.Name(), Otel: &oteltrace.Config{CollectorEndpoint: t.Name()}},
			{Provider: ProviderCloudTrace, ServiceName: t.Name(), CloudTrace: &cloudtrace.Config{ProjectID: t.Name()}},
		} {
			err := cfg.ValidateWithContext(t.Context())
			must.Error(t, err)
			test.StrContains(t, err.Error(), "spanCollectionProbability")

			// Zero is a setting, as long as it is set.
			cfg.SpanCollectionProbability = pointer.To(0.0)
			test.NoError(t, cfg.ValidateWithContext(t.Context()))
		}
	})

	T.Run("no tracing needs no probability", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, (&Config{}).ValidateWithContext(t.Context()))
		test.NoError(t, (&Config{Provider: ProviderNoop}).ValidateWithContext(t.Context()))
	})

	T.Run("probability out of range", func(t *testing.T) {
		t.Parallel()

		for _, probability := range []float64{-0.1, 1.1} {
			cfg := &Config{
				Provider:                  ProviderOtel,
				ServiceName:               t.Name(),
				SpanCollectionProbability: &probability,
				Otel:                      &oteltrace.Config{CollectorEndpoint: t.Name()},
			}

			err := cfg.ValidateWithContext(t.Context())
			must.Error(t, err)
			test.StrContains(t, err.Error(), "spanCollectionProbability")
		}
	})

	T.Run("invalid provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:                  "bogus",
			ServiceName:               t.Name(),
			SpanCollectionProbability: pointer.To(1.0),
		}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})
}

func TestNewTracerProvider(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		tracerProvider, err := NewTracerProvider(t.Context(), cfg)
		test.NoError(t, err)
		test.NotNil(t, tracerProvider)
	})
}
