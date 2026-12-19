package launchdarkly

import (
	"errors"
	"maps"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/featureflags"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/metrics/metricstest"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"

	"github.com/launchdarkly/go-sdk-common/v3/ldvalue"
	"github.com/launchdarkly/go-server-sdk-evaluation/v2/ldmodel"
	"github.com/launchdarkly/go-server-sdk/v6/subsystems"
	"github.com/launchdarkly/go-server-sdk/v6/subsystems/ldstoreimpl"
	"github.com/launchdarkly/go-server-sdk/v6/subsystems/ldstoretypes"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

func evalCtx(targetingKey string) featureflags.EvaluationContext {
	return featureflags.EvaluationContext{TargetingKey: targetingKey}
}

// fakeLaunchDarklyDataSource provides no flag data.
type fakeLaunchDarklyDataSource struct{}

func (f *fakeLaunchDarklyDataSource) Close() error             { return nil }
func (f *fakeLaunchDarklyDataSource) IsInitialized() bool      { return true }
func (f *fakeLaunchDarklyDataSource) Start(ch chan<- struct{}) { close(ch) }

type fakeLaunchDarklyDataSourceBuilder struct{}

func (b *fakeLaunchDarklyDataSourceBuilder) Build(subsystems.ClientContext) (subsystems.DataSource, error) {
	return &fakeLaunchDarklyDataSource{}, nil
}

// testDataSource pushes pre-configured flag data into the SDK on start.
type testDataSource struct {
	sink  subsystems.DataSourceUpdateSink
	flags []ldstoretypes.KeyedItemDescriptor
}

func (ds *testDataSource) Close() error        { return nil }
func (ds *testDataSource) IsInitialized() bool { return true }
func (ds *testDataSource) Start(ch chan<- struct{}) {
	ds.sink.Init([]ldstoretypes.Collection{
		{Kind: ldstoreimpl.Features(), Items: ds.flags},
		{Kind: ldstoreimpl.Segments(), Items: nil},
	})
	close(ch)
}

type testDataSourceBuilder struct {
	flags []ldstoretypes.KeyedItemDescriptor
}

func (b *testDataSourceBuilder) Build(ctx subsystems.ClientContext) (subsystems.DataSource, error) {
	return &testDataSource{
		sink:  ctx.GetDataSourceUpdateSink(),
		flags: b.flags,
	}, nil
}

func flagItem(key string, offValue, onValue *ldvalue.Value) ldstoretypes.KeyedItemDescriptor {
	flag := &ldmodel.FeatureFlag{
		Key:         key,
		On:          true,
		Variations:  []ldvalue.Value{*offValue, *onValue},
		Fallthrough: ldmodel.VariationOrRollout{Variation: ldvalue.NewOptionalInt(1)},
		Version:     1,
	}
	ldmodel.PreprocessFlag(flag)
	return ldstoretypes.KeyedItemDescriptor{
		Key:  key,
		Item: ldstoretypes.ItemDescriptor{Version: 1, Item: flag},
	}
}

func testFlagItems() []ldstoretypes.KeyedItemDescriptor {
	boolOff, boolOn := ldvalue.Bool(false), ldvalue.Bool(true)
	stringOff, stringOn := ldvalue.String("fallback"), ldvalue.String("hello-world")
	intOff, intOn := ldvalue.Int(0), ldvalue.Int(42)
	floatOff, floatOn := ldvalue.Float64(0.0), ldvalue.Float64(3.14)
	objectOff, objectOn := ldvalue.Null(), ldvalue.ObjectBuild().Set("key", ldvalue.String("value")).Build()

	return []ldstoretypes.KeyedItemDescriptor{
		flagItem("bool-flag", &boolOff, &boolOn),
		flagItem("string-flag", &stringOff, &stringOn),
		flagItem("int-flag", &intOff, &intOn),
		flagItem("float-flag", &floatOff, &floatOn),
		flagItem("object-flag", &objectOff, &objectOn),
	}
}

func buildTestManager(t *testing.T, cb circuitbreaking.CircuitBreaker) *FeatureFlagManager {
	t.Helper()

	cfg := &Config{SDKKey: config.Secret(t.Name())}

	ffm, err := NewFeatureFlagManager(
		cfg,
		http.DefaultClient,
		cb,
		withDataSource(&fakeLaunchDarklyDataSourceBuilder{}),
	)
	must.NoError(t, err)
	must.NotNil(t, ffm)

	return ffm
}

func buildTestManagerWithFlags(t *testing.T, cb circuitbreaking.CircuitBreaker, flags []ldstoretypes.KeyedItemDescriptor) *FeatureFlagManager {
	t.Helper()

	ffm, err := NewFeatureFlagManager(
		&Config{SDKKey: testSDKKey},
		http.DefaultClient,
		cb,
		withDataSource(&testDataSourceBuilder{flags: flags}),
	)
	must.NoError(t, err)
	must.NotNil(t, ffm)
	t.Cleanup(func() { _ = ffm.Close() })

	return ffm
}

// withRecordingObserver swaps a RecordingObserver into the manager and returns it,
// so a test can assert which fields an evaluation observed.
func withRecordingObserver(ffm *FeatureFlagManager) *observability.RecordingObserver {
	obs := observability.NewRecordingObserver()
	ffm.O11y = obs

	return obs
}

func TestNewFeatureFlagManager(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{SDKKey: config.Secret(t.Name())}

		actual, err := NewFeatureFlagManager(
			cfg,
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			withDataSource(&fakeLaunchDarklyDataSourceBuilder{}),
		)
		must.NoError(t, err)
		must.NotNil(t, actual)
	})

	T.Run("with missing http client", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{SDKKey: config.Secret(t.Name())}

		actual, err := NewFeatureFlagManager(cfg, nil, cbnoop.NewCircuitBreaker())
		must.Error(t, err)
		must.Nil(t, actual)
	})

	T.Run("with nil config", func(t *testing.T) {
		t.Parallel()

		actual, err := NewFeatureFlagManager(nil, http.DefaultClient, cbnoop.NewCircuitBreaker())
		must.Error(t, err)
		must.Nil(t, actual)
	})

	T.Run("with missing SDK key", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		actual, err := NewFeatureFlagManager(
			cfg,
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			withDataSource(&fakeLaunchDarklyDataSourceBuilder{}),
		)
		must.Error(t, err)
		must.Nil(t, actual)
	})

	T.Run("with zero init timeout gets default", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{SDKKey: config.Secret(t.Name()), InitTimeout: 0}

		actual, err := NewFeatureFlagManager(
			cfg,
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			withDataSource(&fakeLaunchDarklyDataSourceBuilder{}),
		)
		must.NoError(t, err)
		must.NotNil(t, actual)
	})
}

// testSDKKey is untyped so that it is assignable to Config.SDKKey whatever
// string type that field has.
const testSDKKey = "test-sdk-key"

func TestNewFeatureFlagManager_InitTimeout(T *testing.T) {
	T.Parallel()

	T.Run("leaves the caller's config alone", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{SDKKey: testSDKKey}

		actual, err := NewFeatureFlagManager(
			cfg,
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			withDataSource(&fakeLaunchDarklyDataSourceBuilder{}),
		)
		must.NoError(t, err)
		must.NotNil(t, actual)
		t.Cleanup(func() { test.NoError(t, actual.Close()) })

		test.Eq(t, &Config{SDKKey: testSDKKey}, cfg, test.Sprint("the constructor wrote its default into the caller's config"))
	})

	T.Run("refuses a negative timeout", func(t *testing.T) {
		t.Parallel()

		actual, err := NewFeatureFlagManager(
			&Config{SDKKey: testSDKKey, InitTimeout: -1},
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			withDataSource(&fakeLaunchDarklyDataSourceBuilder{}),
		)
		test.ErrorIs(t, err, ErrNegativeInitTimeout)
		test.Nil(t, actual)
	})
}

// refusingTransport fails every request and counts them, so a test can show a
// client made no network call.
type refusingTransport struct {
	calls atomic.Int64
}

func (r *refusingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.calls.Add(1)
	return nil, errors.New("this client makes no network calls")
}

// logLine is one line a recordingLogger was given.
type logLine struct {
	values  map[string]any
	message string
	level   logging.Level
}

// recordingLogger keeps what it was told, so a test can assert what an offline
// manager logged and with which values. Derived loggers share the root's lines.
type recordingLogger struct {
	lines  *[]logLine
	values map[string]any
	mu     *sync.Mutex
}

func newRecordingLogger() *recordingLogger {
	return &recordingLogger{lines: &[]logLine{}, values: map[string]any{}, mu: &sync.Mutex{}}
}

func (l *recordingLogger) record(level logging.Level, message string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	*l.lines = append(*l.lines, logLine{level: level, message: message, values: maps.Clone(l.values)})
}

func (l *recordingLogger) at(level logging.Level) []logLine {
	l.mu.Lock()
	defer l.mu.Unlock()

	var out []logLine
	for i := range *l.lines {
		if (*l.lines)[i].level == level {
			out = append(out, (*l.lines)[i])
		}
	}

	return out
}

func (l *recordingLogger) with(values map[string]any) logging.Logger {
	merged := maps.Clone(l.values)
	maps.Copy(merged, values)

	return &recordingLogger{lines: l.lines, values: merged, mu: l.mu}
}

func (l *recordingLogger) Info(message string)           { l.record(logging.InfoLevel, message) }
func (l *recordingLogger) Debug(message string)          { l.record(logging.DebugLevel, message) }
func (l *recordingLogger) Warn(message string)           { l.record(logging.WarnLevel, message) }
func (l *recordingLogger) Error(message string, _ error) { l.record(logging.ErrorLevel, message) }

func (l *recordingLogger) SetRequestIDFunc(logging.RequestIDFunc) {}

func (l *recordingLogger) Clone() logging.Logger { return l.with(nil) }
func (l *recordingLogger) WithName(name string) logging.Logger {
	return l.with(map[string]any{logging.LoggerNameKey: name})
}
func (l *recordingLogger) WithValues(v map[string]any) logging.Logger { return l.with(v) }
func (l *recordingLogger) WithValue(k string, v any) logging.Logger {
	return l.with(map[string]any{k: v})
}
func (l *recordingLogger) WithRequest(*http.Request) logging.Logger   { return l.with(nil) }
func (l *recordingLogger) WithResponse(*http.Response) logging.Logger { return l.with(nil) }
func (l *recordingLogger) WithError(error) logging.Logger             { return l.with(nil) }
func (l *recordingLogger) WithSpan(trace.Span) logging.Logger         { return l.with(nil) }

func TestNewFeatureFlagManager_WithOffline(T *testing.T) {
	T.Parallel()

	T.Run("answers like a LaunchDarkly with no flags, without the network", func(t *testing.T) {
		t.Parallel()

		transport := &refusingTransport{}
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return true },
			SucceededFunc:  func() {},
			FailedFunc:     func() {},
		}

		ffm, err := NewFeatureFlagManager(
			&Config{SDKKey: testSDKKey},
			&http.Client{Transport: transport},
			cb,
			WithOffline(),
		)
		must.NoError(t, err)
		must.NotNil(t, ffm)

		str, err := ffm.GetStringValue(t.Context(), "any-flag", "the-default", evalCtx("user123"))
		test.ErrorIs(t, err, featureflags.ErrFlagNotFound)
		test.EqOp(t, "the-default", str)

		i, err := ffm.GetInt64Value(t.Context(), "any-flag", 42, evalCtx("user123"))
		test.ErrorIs(t, err, featureflags.ErrFlagNotFound)
		test.EqOp(t, int64(42), i)

		f, err := ffm.GetFloat64Value(t.Context(), "any-flag", 1.5, evalCtx("user123"))
		test.ErrorIs(t, err, featureflags.ErrFlagNotFound)
		test.EqOp(t, 1.5, f)

		obj, err := ffm.GetObjectValue(t.Context(), "any-flag", "the-default", evalCtx("user123"))
		test.ErrorIs(t, err, featureflags.ErrFlagNotFound)
		test.Eq[any](t, "the-default", obj)

		// LaunchDarkly reports a missing boolean flag as missing too (see the
		// "with flag not found" case of TestFeatureFlagManager_CanUseFeature), so
		// offline CanUseFeature is (false, ErrFlagNotFound), the same answer an
		// online manager gives for a flag nobody has created.
		allowed, err := ffm.CanUseFeature(t.Context(), "any-flag", evalCtx("user123"))
		test.ErrorIs(t, err, featureflags.ErrFlagNotFound)
		test.False(t, allowed)

		// Every one of those is a correct negative answer, not a failing service.
		test.SliceLen(t, 0, cb.FailedCalls())
		test.SliceLen(t, 5, cb.SucceededCalls())

		must.NoError(t, ffm.Close())
		test.EqOp(t, int64(0), transport.calls.Load())
	})

	T.Run("a breaker with a hair trigger stays closed across many reads", func(t *testing.T) {
		t.Parallel()

		// One failure in two samples would trip this breaker.
		cb, err := circuitbreakingcfg.NewCircuitBreaker(t.Context(), &circuitbreakingcfg.Config{
			Name:                   t.Name(),
			ErrorRate:              1,
			MinimumSampleThreshold: 2,
		})
		must.NoError(t, err)

		ffm, err := NewFeatureFlagManager(
			&Config{SDKKey: testSDKKey},
			&http.Client{Transport: &refusingTransport{}},
			cb,
			WithOffline(),
		)
		must.NoError(t, err)
		t.Cleanup(func() { _ = ffm.Close() })

		for range 50 {
			_, err = ffm.GetStringValue(t.Context(), "any-flag", "the-default", evalCtx("user123"))
			must.ErrorIs(t, err, featureflags.ErrFlagNotFound)

			_, err = ffm.CanUseFeature(t.Context(), "any-flag", evalCtx("user123"))
			must.ErrorIs(t, err, featureflags.ErrFlagNotFound)
		}

		test.True(t, cb.CanProceed())
	})

	T.Run("warns once at construction and marks the manager's logger", func(t *testing.T) {
		t.Parallel()

		logger := newRecordingLogger()

		ffm, err := NewFeatureFlagManager(
			&Config{SDKKey: testSDKKey},
			&http.Client{Transport: &refusingTransport{}},
			cbnoop.NewCircuitBreaker(),
			WithOffline(),
			WithLogger(logger),
		)
		must.NoError(t, err)
		t.Cleanup(func() { _ = ffm.Close() })

		warnings := logger.at(logging.WarnLevel)
		must.SliceLen(t, 1, warnings)
		test.StrContains(t, warnings[0].message, "OFFLINE")
		test.StrContains(t, warnings[0].message, "no network calls")
		test.Eq[any](t, true, warnings[0].values[offlineKey])

		// Everything the manager logs afterwards carries the attribute too, so
		// an evaluation's log lines say the manager is offline.
		ffm.O11y.Logger().Info("probe")
		probes := logger.at(logging.InfoLevel)
		must.SliceLen(t, 1, probes)
		test.Eq[any](t, true, probes[0].values[offlineKey])
	})

	T.Run("an online manager neither warns nor carries the attribute", func(t *testing.T) {
		t.Parallel()

		logger := newRecordingLogger()

		ffm, err := NewFeatureFlagManager(
			&Config{SDKKey: testSDKKey},
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			withDataSource(&fakeLaunchDarklyDataSourceBuilder{}),
			WithLogger(logger),
		)
		must.NoError(t, err)
		t.Cleanup(func() { _ = ffm.Close() })

		test.SliceLen(t, 0, logger.at(logging.WarnLevel))

		ffm.O11y.Logger().Info("probe")
		probes := logger.at(logging.InfoLevel)
		must.SliceLen(t, 1, probes)
		_, marked := probes[0].values[offlineKey]
		test.False(t, marked)
	})

	T.Run("conflicts with flag files", func(t *testing.T) {
		t.Parallel()

		ffm, err := NewFeatureFlagManager(
			&Config{SDKKey: testSDKKey},
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			WithOffline(),
			WithFlagFiles(filepath.Join("testdata", "flags.json")),
		)
		test.ErrorIs(t, err, ErrConflictingDataSources)
		test.Nil(t, ffm)
	})
}

func TestNewFeatureFlagManager_WithFlagFiles(T *testing.T) {
	T.Parallel()

	T.Run("evaluates flags defined in the file", func(t *testing.T) {
		t.Parallel()

		transport := &refusingTransport{}

		ffm, err := NewFeatureFlagManager(
			&Config{SDKKey: testSDKKey},
			&http.Client{Transport: transport},
			cbnoop.NewCircuitBreaker(),
			WithFlagFiles(filepath.Join("testdata", "flags.json")),
		)
		must.NoError(t, err)
		must.NotNil(t, ffm)
		t.Cleanup(func() { _ = ffm.Close() })

		allowed, err := ffm.CanUseFeature(t.Context(), "file-bool-flag", evalCtx("user123"))
		test.NoError(t, err)
		test.True(t, allowed)

		str, err := ffm.GetStringValue(t.Context(), "file-string-flag", "fallback", evalCtx("user123"))
		test.NoError(t, err)
		test.EqOp(t, "from-a-file", str)

		i, err := ffm.GetInt64Value(t.Context(), "file-int-flag", 0, evalCtx("user123"))
		test.NoError(t, err)
		test.EqOp(t, int64(7), i)

		_, err = ffm.GetStringValue(t.Context(), "not-in-the-file", "fallback", evalCtx("user123"))
		test.ErrorIs(t, err, featureflags.ErrFlagNotFound)

		test.EqOp(t, int64(0), transport.calls.Load())
	})

	T.Run("a missing file is a construction error", func(t *testing.T) {
		t.Parallel()

		ffm, err := NewFeatureFlagManager(
			&Config{SDKKey: testSDKKey},
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			WithFlagFiles(filepath.Join(t.TempDir(), "absent.json")),
		)
		test.Error(t, err)
		test.Nil(t, ffm)
	})

	T.Run("no paths is a construction error", func(t *testing.T) {
		t.Parallel()

		ffm, err := NewFeatureFlagManager(
			&Config{SDKKey: testSDKKey},
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			WithFlagFiles(),
		)
		test.ErrorIs(t, err, ErrNoFlagFiles)
		test.Nil(t, ffm)
	})
}

func TestNewFeatureFlagManager_metricInitErrors(T *testing.T) {
	T.Parallel()

	T.Run("with error creating eval counter", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, serviceName+"_evaluations", counterName)
				return metricstest.Int64Counter(t, "x"), errors.New("arbitrary")
			},
		}

		actual, err := NewFeatureFlagManager(
			&Config{SDKKey: config.Secret(t.Name())},
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			WithMetricsProvider(mp),
		)
		must.Error(t, err)
		must.Nil(t, actual)
		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})

	T.Run("with error creating error counter", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				switch counterName {
				case serviceName + "_evaluations":
					return metricstest.Int64Counter(t, "x"), nil
				case serviceName + "_errors":
					return metricstest.Int64Counter(t, "x"), errors.New("arbitrary")
				}
				t.Fatalf("unexpected NewInt64Counter call: %q", counterName)
				return nil, nil
			},
		}

		actual, err := NewFeatureFlagManager(
			&Config{SDKKey: config.Secret(t.Name())},
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			WithMetricsProvider(mp),
		)
		must.Error(t, err)
		must.Nil(t, actual)
		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
	})

	T.Run("with error creating latency histogram", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(string, ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				return metricstest.Int64Counter(t, "x"), nil
			},
			NewFloat64HistogramFunc: func(histName string, _ ...metric.Float64HistogramOption) (metrics.Float64Histogram, error) {
				test.EqOp(t, serviceName+"_latency_ms", histName)
				return nil, errors.New("arbitrary")
			},
		}

		actual, err := NewFeatureFlagManager(
			&Config{SDKKey: config.Secret(t.Name())},
			http.DefaultClient,
			cbnoop.NewCircuitBreaker(),
			WithMetricsProvider(mp),
		)
		must.Error(t, err)
		must.Nil(t, actual)
		test.SliceLen(t, 1, mp.NewFloat64HistogramCalls())
	})
}

func TestFeatureFlagManager_CanUseFeature(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		ffm := buildTestManagerWithFlags(t, cbnoop.NewCircuitBreaker(), testFlagItems())
		obs := withRecordingObserver(ffm)

		result, err := ffm.CanUseFeature(ctx, "bool-flag", evalCtx("user123"))
		test.NoError(t, err)
		test.True(t, result)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.UserIDKey: "user123",
			"feature":      "bool-flag",
		})
	})

	T.Run("with flag not found", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return true },
			SucceededFunc:  func() {},
			FailedFunc:     func() {},
		}

		ffm := buildTestManager(t, cb)
		obs := withRecordingObserver(ffm)

		result, err := ffm.CanUseFeature(ctx, "nonexistent-flag", evalCtx("user123"))
		test.ErrorIs(t, err, featureflags.ErrFlagNotFound)
		test.False(t, result)
		test.SliceLen(t, 1, cb.CanProceedCalls())

		// The provider answered, and answering is not what a failing service does.
		// Scoring this a failure is what let a flag name shipped ahead of its flag
		// open the breaker every other flag in the process shares.
		test.SliceLen(t, 0, cb.FailedCalls())
		test.SliceLen(t, 1, cb.SucceededCalls())

		// Even though evaluation failed, the values must still have been observed,
		// and the failure itself recorded on the operation.
		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.UserIDKey: "user123",
			"feature":      "nonexistent-flag",
		})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("with broken circuit", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return false },
		}

		ffm := buildTestManager(t, cb)

		result, err := ffm.CanUseFeature(ctx, "some-flag", evalCtx("user123"))
		test.ErrorIs(t, err, circuitbreaking.ErrCircuitBroken)
		test.False(t, result)
		test.SliceLen(t, 1, cb.CanProceedCalls())
	})
}

func TestFeatureFlagManager_GetStringValue(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		ffm := buildTestManagerWithFlags(t, cbnoop.NewCircuitBreaker(), testFlagItems())
		obs := withRecordingObserver(ffm)

		result, err := ffm.GetStringValue(ctx, "string-flag", "fallback", evalCtx("user123"))
		test.NoError(t, err)
		test.EqOp(t, "hello-world", result)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.UserIDKey: "user123",
			"feature":      "string-flag",
		})
	})

	T.Run("with flag not found", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return true },
			SucceededFunc:  func() {},
			FailedFunc:     func() {},
		}

		ffm := buildTestManager(t, cb)

		result, err := ffm.GetStringValue(ctx, "nonexistent-flag", "fallback", evalCtx("user123"))
		test.ErrorIs(t, err, featureflags.ErrFlagNotFound)
		test.EqOp(t, "fallback", result)
		test.SliceLen(t, 1, cb.CanProceedCalls())
		test.SliceLen(t, 0, cb.FailedCalls())
		test.SliceLen(t, 1, cb.SucceededCalls())
	})

	T.Run("with broken circuit", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return false },
		}

		ffm := buildTestManager(t, cb)

		result, err := ffm.GetStringValue(ctx, "some-flag", "fallback", evalCtx("user123"))
		test.ErrorIs(t, err, circuitbreaking.ErrCircuitBroken)
		test.EqOp(t, "fallback", result)
		test.SliceLen(t, 1, cb.CanProceedCalls())
	})

	// The counterweight to the "flag not found" cases: only a missing flag is
	// exempt from the breaker. Asking for a bool flag as a string resolves
	// TYPE_MISMATCH, which is a flag the provider cannot serve as asked, and that
	// still counts against it.
	T.Run("with a resolution failure that is not a missing flag", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return true },
			SucceededFunc:  func() {},
			FailedFunc:     func() {},
		}

		ffm := buildTestManagerWithFlags(t, cb, testFlagItems())

		result, err := ffm.GetStringValue(ctx, "bool-flag", "fallback", evalCtx("user123"))
		test.Error(t, err)
		test.False(t, errors.Is(err, featureflags.ErrFlagNotFound))
		test.EqOp(t, "fallback", result)
		test.SliceLen(t, 1, cb.FailedCalls())
		test.SliceLen(t, 0, cb.SucceededCalls())
	})
}

func TestFeatureFlagManager_GetInt64Value(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		ffm := buildTestManagerWithFlags(t, cbnoop.NewCircuitBreaker(), testFlagItems())
		obs := withRecordingObserver(ffm)

		result, err := ffm.GetInt64Value(ctx, "int-flag", int64(0), evalCtx("user123"))
		test.NoError(t, err)
		test.EqOp(t, int64(42), result)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.UserIDKey: "user123",
			"feature":      "int-flag",
		})
	})

	T.Run("with flag not found", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return true },
			SucceededFunc:  func() {},
			FailedFunc:     func() {},
		}

		ffm := buildTestManager(t, cb)

		result, err := ffm.GetInt64Value(ctx, "nonexistent-flag", int64(42), evalCtx("user123"))
		test.ErrorIs(t, err, featureflags.ErrFlagNotFound)
		test.EqOp(t, int64(42), result)
		test.SliceLen(t, 1, cb.CanProceedCalls())
		test.SliceLen(t, 0, cb.FailedCalls())
		test.SliceLen(t, 1, cb.SucceededCalls())
	})

	T.Run("with broken circuit", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return false },
		}

		ffm := buildTestManager(t, cb)

		result, err := ffm.GetInt64Value(ctx, "some-flag", int64(42), evalCtx("user123"))
		test.ErrorIs(t, err, circuitbreaking.ErrCircuitBroken)
		test.EqOp(t, int64(42), result)
		test.SliceLen(t, 1, cb.CanProceedCalls())
	})
}

func TestFeatureFlagManager_GetFloat64Value(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		ffm := buildTestManagerWithFlags(t, cbnoop.NewCircuitBreaker(), testFlagItems())
		obs := withRecordingObserver(ffm)

		result, err := ffm.GetFloat64Value(ctx, "float-flag", 0.0, evalCtx("user123"))
		test.NoError(t, err)
		test.InDelta(t, 3.14, result, 1e-9)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.UserIDKey: "user123",
			"feature":      "float-flag",
		})
	})

	T.Run("with flag not found", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return true },
			SucceededFunc:  func() {},
			FailedFunc:     func() {},
		}

		ffm := buildTestManager(t, cb)

		result, err := ffm.GetFloat64Value(ctx, "nonexistent-flag", 3.14, evalCtx("user123"))
		test.ErrorIs(t, err, featureflags.ErrFlagNotFound)
		test.InDelta(t, 3.14, result, 1e-9)
		test.SliceLen(t, 1, cb.CanProceedCalls())
		test.SliceLen(t, 0, cb.FailedCalls())
		test.SliceLen(t, 1, cb.SucceededCalls())
	})

	T.Run("with broken circuit", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return false },
		}

		ffm := buildTestManager(t, cb)

		result, err := ffm.GetFloat64Value(ctx, "some-flag", 3.14, evalCtx("user123"))
		test.ErrorIs(t, err, circuitbreaking.ErrCircuitBroken)
		test.InDelta(t, 3.14, result, 1e-9)
		test.SliceLen(t, 1, cb.CanProceedCalls())
	})
}

func TestFeatureFlagManager_GetObjectValue(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		ffm := buildTestManagerWithFlags(t, cbnoop.NewCircuitBreaker(), testFlagItems())
		obs := withRecordingObserver(ffm)

		def := map[string]any{"default": true}
		result, err := ffm.GetObjectValue(ctx, "object-flag", def, evalCtx("user123"))
		test.NoError(t, err)
		test.Eq[any](t, map[string]any{"key": "value"}, result)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.UserIDKey: "user123",
			"feature":      "object-flag",
		})
	})

	T.Run("with flag not found", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return true },
			SucceededFunc:  func() {},
			FailedFunc:     func() {},
		}

		ffm := buildTestManager(t, cb)

		def := map[string]any{"k": "v"}
		result, err := ffm.GetObjectValue(ctx, "nonexistent-flag", def, evalCtx("user123"))
		test.ErrorIs(t, err, featureflags.ErrFlagNotFound)
		test.Eq[any](t, def, result)
		test.SliceLen(t, 1, cb.CanProceedCalls())
		test.SliceLen(t, 0, cb.FailedCalls())
		test.SliceLen(t, 1, cb.SucceededCalls())
	})

	T.Run("with broken circuit", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CanProceedFunc: func() bool { return false },
		}

		ffm := buildTestManager(t, cb)

		def := map[string]any{"k": "v"}
		result, err := ffm.GetObjectValue(ctx, "some-flag", def, evalCtx("user123"))
		test.ErrorIs(t, err, circuitbreaking.ErrCircuitBroken)
		test.Eq[any](t, def, result)
		test.SliceLen(t, 1, cb.CanProceedCalls())
	})
}

func TestFeatureFlagManager_Close(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ffm := buildTestManager(t, cbnoop.NewCircuitBreaker())

		err := ffm.Close()
		test.NoError(t, err)
	})
}
