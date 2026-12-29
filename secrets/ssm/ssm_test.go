package ssm

import (
	"context"
	"errors"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/metrics/metricstest"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"
	"github.com/primandproper/primitives-go/v3/secrets"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
)

// newRecordingSource builds a SecretSource with a RecordingObserver swapped
// in, so a test can both drive GetSecret and assert which fields it observed.
func newRecordingSource(t *testing.T, cfg *Config, client GetParameterAPI) (*SecretSource, *observability.RecordingObserver) {
	t.Helper()

	source, err := NewSecretSource(context.Background(), cfg, client)
	must.NoError(t, err)
	must.NotNil(t, source)

	obs := observability.NewRecordingObserver()
	source.o11y = obs

	return source, obs
}

func TestNewSecretSource(T *testing.T) {
	T.Parallel()

	T.Run("nil config returns error", func(t *testing.T) {
		t.Parallel()
		source, err := NewSecretSource(context.Background(), nil, nil)
		must.Error(t, err)
		test.Nil(t, source)
		test.StrContains(t, err.Error(), "config is required")
	})

	T.Run("missing Region returns error", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Region: ""}
		source, err := NewSecretSource(context.Background(), cfg, nil)
		must.Error(t, err)
		test.Nil(t, source)
	})

	T.Run("with mock client succeeds", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Region: "us-east-1"}
		mc := &mockSSMClient{value: "param-value"}
		source, err := NewSecretSource(context.Background(), cfg, mc)
		must.NoError(t, err)
		must.NotNil(t, source)
	})

	T.Run("without a client builds one over the SDK", func(t *testing.T) {
		t.Parallel()

		// Hermetic: LoadDefaultConfig and NewFromConfig resolve configuration
		// and build a client struct without contacting anything.
		source, err := NewSecretSource(context.Background(), &Config{Region: "us-east-1"}, nil)
		must.NoError(t, err)
		must.NotNil(t, source)

		_, isSDKClient := source.client.(*sdkClient)
		test.True(t, isSDKClient)
	})

	T.Run("with error creating lookup counter", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, name+"_lookups", counterName)
				return metricstest.Int64Counter(t, "x"), errors.New("arbitrary")
			},
		}

		cfg := &Config{Region: "us-east-1"}
		source, err := NewSecretSource(context.Background(), cfg, &mockSSMClient{}, WithMetricsProvider(mp))
		must.Error(t, err)
		test.Nil(t, source)

		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})

	T.Run("with error creating error counter", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				switch counterName {
				case name + "_lookups":
					return metricstest.Int64Counter(t, "x"), nil
				case name + "_errors":
					return metricstest.Int64Counter(t, "x"), errors.New("arbitrary")
				}
				t.Fatalf("unexpected NewInt64Counter call: %q", counterName)
				return nil, nil
			},
		}

		cfg := &Config{Region: "us-east-1"}
		source, err := NewSecretSource(context.Background(), cfg, &mockSSMClient{}, WithMetricsProvider(mp))
		must.Error(t, err)
		test.Nil(t, source)

		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
	})

	T.Run("with error creating latency histogram", func(t *testing.T) {
		t.Parallel()

		noopMP := metricsnoop.NewMetricsProvider()
		h, histErr := noopMP.NewFloat64Histogram("test")
		must.NoError(t, histErr)

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(_ string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				return metricstest.Int64Counter(t, "x"), nil
			},
			NewFloat64HistogramFunc: func(histName string, _ ...metric.Float64HistogramOption) (metrics.Float64Histogram, error) {
				test.EqOp(t, name+"_latency_ms", histName)
				return h, errors.New("arbitrary")
			},
		}

		cfg := &Config{Region: "us-east-1"}
		source, err := NewSecretSource(context.Background(), cfg, &mockSSMClient{}, WithMetricsProvider(mp))
		must.Error(t, err)
		test.Nil(t, source)

		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
		test.SliceLen(t, 1, mp.NewFloat64HistogramCalls())
	})
}

func TestSSMSecretSource_GetSecret(T *testing.T) {
	T.Parallel()

	T.Run("success", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Region: "us-east-1"}
		mc := &mockSSMClient{value: "my-param-value"}
		source, obs := newRecordingSource(t, cfg, mc)

		got, err := source.GetSecret(t.Context(), "MY_PARAM")
		must.NoError(t, err)
		test.EqOp(t, "my-param-value", got)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.SecretNameKey: "MY_PARAM",
		})
	})

	T.Run("error from client", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Region: "us-east-1"}
		mc := &mockSSMClient{err: errors.New("ssm error")}
		source, obs := newRecordingSource(t, cfg, mc)

		_, err := source.GetSecret(t.Context(), "MY_PARAM")
		must.Error(t, err)
		test.StrContains(t, err.Error(), "ssm error")

		// Even though the lookup failed, the parameter name must still have been
		// observed, and the failure itself recorded on the operation.
		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.SecretNameKey: "MY_PARAM",
		})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("a missing parameter is reported as not found", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Region: "us-east-1"}
		mc := &mockSSMClient{notFound: true}
		source, obs := newRecordingSource(t, cfg, mc)

		got, err := source.GetSecret(t.Context(), "MISSING_PARAM")
		must.Error(t, err)
		test.True(t, errors.Is(err, secrets.ErrSecretNotFound))
		test.EqOp(t, "", got)

		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.SecretNameKey: "MISSING_PARAM",
		})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("name with prefix", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Region: "us-east-1", Prefix: "/myapp/"}
		mc := &mockSSMClient{value: "prefixed-value"}
		source, err := NewSecretSource(context.Background(), cfg, mc)
		must.NoError(t, err)

		got, err := source.GetSecret(context.Background(), "MY_PARAM")
		must.NoError(t, err)
		test.EqOp(t, "prefixed-value", got)
		test.EqOp(t, "/myapp/MY_PARAM", mc.lastName)
	})

	T.Run("prefix without trailing slash still gets a separator", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Region: "us-east-1", Prefix: "/myapp"}
		mc := &mockSSMClient{value: "prefixed-value"}
		source, err := NewSecretSource(context.Background(), cfg, mc)
		must.NoError(t, err)

		got, err := source.GetSecret(context.Background(), "MY_PARAM")
		must.NoError(t, err)
		test.EqOp(t, "prefixed-value", got)
		test.EqOp(t, "/myapp/MY_PARAM", mc.lastName)
	})

	T.Run("an absolute name is used as given without a prefix", func(t *testing.T) {
		t.Parallel()
		mc := &mockSSMClient{value: "path-value"}
		source, err := NewSecretSource(t.Context(), &Config{Region: "us-east-1"}, mc)
		must.NoError(t, err)

		got, err := source.GetSecret(t.Context(), "/existing/path/param")
		must.NoError(t, err)
		test.EqOp(t, "path-value", got)
		test.EqOp(t, "/existing/path/param", mc.lastName)
	})

	T.Run("an absolute name is rejected without a call when a prefix is configured", func(t *testing.T) {
		t.Parallel()
		mc := &mockSSMClient{value: "path-value"}
		source, obs := newRecordingSource(t, &Config{Region: "us-east-1", Prefix: "/myapp/"}, mc)

		got, err := source.GetSecret(t.Context(), "/existing/path/param")
		test.ErrorIs(t, err, secrets.ErrNameOutsideScope)
		test.False(t, errors.Is(err, secrets.ErrSecretNotFound))
		test.EqOp(t, "", got)
		test.EqOp(t, "", mc.lastName)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.SecretNameKey: "/existing/path/param",
		})
	})
}

func TestSSMSecretSource_Close(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Region: "us-east-1"}
		mc := &mockSSMClient{}
		source, err := NewSecretSource(context.Background(), cfg, mc)
		must.NoError(t, err)

		err = source.Close()
		must.NoError(t, err)
	})
}

type mockSSMClient struct {
	err      error
	value    string
	lastName string
	notFound bool
}

func (m *mockSSMClient) GetParameter(_ context.Context, name string) (string, error) {
	m.lastName = name
	if m.err != nil {
		return "", m.err
	}
	if m.notFound {
		return "", secrets.ErrSecretNotFound
	}
	return m.value, nil
}
