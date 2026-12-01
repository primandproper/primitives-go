package keyring

import (
	"context"
	"errors"
	"sync"
	"testing"

	platformerrors "github.com/primandproper/primitives-go/v2/errors"
	"github.com/primandproper/primitives-go/v2/observability"
	"github.com/primandproper/primitives-go/v2/observability/keys"
	"github.com/primandproper/primitives-go/v2/observability/metrics"
	"github.com/primandproper/primitives-go/v2/observability/metrics/metricstest"
	metricsmock "github.com/primandproper/primitives-go/v2/observability/metrics/mock"
	metricsnoop "github.com/primandproper/primitives-go/v2/observability/metrics/noop"
	"github.com/primandproper/primitives-go/v2/secrets"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	gokeyring "github.com/zalando/go-keyring"
	"go.opentelemetry.io/otel/metric"
)

const testService = "primitives-go-test"

// fakeStore stands in for the operating system's credential store. It behaves
// as go-keyring documents the real ones do — ErrNotFound for an absent entry,
// overwrite on Set — and counts every call, so a test can assert that a refused
// call never reached it. A non-nil err is returned from every method instead.
type fakeStore struct {
	err     error
	entries map[[2]string]string
	calls   int
	mu      sync.Mutex
}

func newFakeStore() *fakeStore {
	return &fakeStore{entries: map[[2]string]string{}}
}

func (f *fakeStore) Get(service, user string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++
	if f.err != nil {
		return "", f.err
	}

	value, ok := f.entries[[2]string{service, user}]
	if !ok {
		return "", gokeyring.ErrNotFound
	}

	return value, nil
}

func (f *fakeStore) Set(service, user, password string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++
	if f.err != nil {
		return f.err
	}

	f.entries[[2]string{service, user}] = password

	return nil
}

func (f *fakeStore) Delete(service, user string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++
	if f.err != nil {
		return f.err
	}

	key := [2]string{service, user}
	if _, ok := f.entries[key]; !ok {
		return gokeyring.ErrNotFound
	}
	delete(f.entries, key)

	return nil
}

func (f *fakeStore) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls
}

// newTestSource builds a SecretSource over a fakeStore with a RecordingObserver
// swapped in, so a test can drive it without touching a real credential store
// and assert which fields it observed.
func newTestSource(t *testing.T) (*SecretSource, *fakeStore, *observability.RecordingObserver) {
	t.Helper()

	source, err := NewSecretSource(testService)
	must.NoError(t, err)

	fake := newFakeStore()
	source.store = fake

	obs := observability.NewRecordingObserver()
	source.o11y = obs

	return source, fake, obs
}

// assertValueNeverObserved fails if any recorded observation carries value, on
// either pillar.
func assertValueNeverObserved(t *testing.T, obs *observability.RecordingObserver, value string) {
	t.Helper()

	stream := obs.Stream()
	for i := range stream {
		test.NotEq(t, any(value), stream[i].Value, test.Sprintf("secret value observed under %q", stream[i].Key))
	}
}

func canceledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	return ctx
}

func TestNewSecretSource(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		source, err := NewSecretSource(testService)
		must.NoError(t, err)
		must.NotNil(t, source)

		test.EqOp(t, testService, source.service)
		_, isOS := source.store.(osStore)
		test.True(t, isOS)
	})

	T.Run("with empty service", func(t *testing.T) {
		t.Parallel()

		source, err := NewSecretSource("")
		must.Error(t, err)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
		test.Nil(t, source)
	})

	T.Run("with error creating lookup counter", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, name+"_lookups", counterName)
				return metricstest.Int64Counter(t, "x"), errors.New("arbitrary")
			},
		}

		source, err := NewSecretSource(testService, WithMetricsProvider(mp))
		must.Error(t, err)
		test.Nil(t, source)

		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})

	T.Run("with error creating lookup error counter", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				if counterName == name+"_lookup_errors" {
					return metricstest.Int64Counter(t, "x"), errors.New("arbitrary")
				}
				return metricstest.Int64Counter(t, "x"), nil
			},
		}

		source, err := NewSecretSource(testService, WithMetricsProvider(mp))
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

		source, err := NewSecretSource(testService, WithMetricsProvider(mp))
		must.Error(t, err)
		test.Nil(t, source)

		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
		test.SliceLen(t, 1, mp.NewFloat64HistogramCalls())
	})
}

func TestSecretSource_GetSecret(T *testing.T) {
	T.Parallel()

	T.Run("returns a stored secret", func(t *testing.T) {
		t.Parallel()

		source, fake, obs := newTestSource(t)
		fake.entries[[2]string{testService, "token"}] = "hunter2"

		got, err := source.GetSecret(context.Background(), "token")
		must.NoError(t, err)
		test.EqOp(t, "hunter2", got)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.SecretNameKey: "token",
		})
		assertValueNeverObserved(t, obs, "hunter2")
	})

	T.Run("reads under the service it was constructed with", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)
		fake.entries[[2]string{"some-other-service", "token"}] = "theirs"

		_, err := source.GetSecret(context.Background(), "token")
		test.ErrorIs(t, err, secrets.ErrSecretNotFound)
	})

	T.Run("not found matches ErrSecretNotFound", func(t *testing.T) {
		t.Parallel()

		source, _, obs := newTestSource(t)

		got, err := source.GetSecret(context.Background(), "absent")
		must.Error(t, err)
		test.ErrorIs(t, err, secrets.ErrSecretNotFound)
		test.ErrorIs(t, err, gokeyring.ErrNotFound)
		test.EqOp(t, "", got)

		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.SecretNameKey: "absent",
		})
		test.SliceLen(t, 1, op.Errors)
	})

	T.Run("store error passes through", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)
		storeErr := errors.New("no credential store on this machine")
		fake.err = storeErr

		_, err := source.GetSecret(context.Background(), "token")
		must.Error(t, err)
		test.ErrorIs(t, err, storeErr)
		test.False(t, errors.Is(err, secrets.ErrSecretNotFound))
	})

	T.Run("empty name is rejected without asking the store", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)

		_, err := source.GetSecret(context.Background(), "")
		must.Error(t, err)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
		test.EqOp(t, 0, fake.callCount())
	})

	T.Run("done context is returned without asking the store", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)

		_, err := source.GetSecret(canceledContext(), "token")
		must.Error(t, err)
		test.ErrorIs(t, err, context.Canceled)
		test.EqOp(t, 0, fake.callCount())
	})
}

func TestSecretSource_SetSecret(T *testing.T) {
	T.Parallel()

	T.Run("stores a secret", func(t *testing.T) {
		t.Parallel()

		source, fake, obs := newTestSource(t)
		ctx := context.Background()

		must.NoError(t, source.SetSecret(ctx, "token", "hunter2"))
		test.EqOp(t, "hunter2", fake.entries[[2]string{testService, "token"}])

		got, err := source.GetSecret(ctx, "token")
		must.NoError(t, err)
		test.EqOp(t, "hunter2", got)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.SecretNameKey: "token",
		})
		assertValueNeverObserved(t, obs, "hunter2")
	})

	T.Run("overwrites a secret already there", func(t *testing.T) {
		t.Parallel()

		source, _, _ := newTestSource(t)
		ctx := context.Background()

		must.NoError(t, source.SetSecret(ctx, "token", "first"))
		must.NoError(t, source.SetSecret(ctx, "token", "second"))

		got, err := source.GetSecret(ctx, "token")
		must.NoError(t, err)
		test.EqOp(t, "second", got)
	})

	T.Run("store error passes through", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)
		fake.err = gokeyring.ErrSetDataTooBig

		err := source.SetSecret(context.Background(), "token", "hunter2")
		must.Error(t, err)
		test.ErrorIs(t, err, gokeyring.ErrSetDataTooBig)
	})

	T.Run("empty name is rejected without asking the store", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)

		err := source.SetSecret(context.Background(), "", "hunter2")
		must.Error(t, err)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
		test.EqOp(t, 0, fake.callCount())
	})

	T.Run("empty value is rejected without asking the store", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)

		err := source.SetSecret(context.Background(), "token", "")
		must.Error(t, err)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
		test.EqOp(t, 0, fake.callCount())
	})

	T.Run("done context is returned without asking the store", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)

		err := source.SetSecret(canceledContext(), "token", "hunter2")
		must.Error(t, err)
		test.ErrorIs(t, err, context.Canceled)
		test.EqOp(t, 0, fake.callCount())
	})
}

func TestSecretSource_DeleteSecret(T *testing.T) {
	T.Parallel()

	T.Run("removes a stored secret", func(t *testing.T) {
		t.Parallel()

		source, fake, obs := newTestSource(t)
		ctx := context.Background()
		fake.entries[[2]string{testService, "token"}] = "hunter2"

		must.NoError(t, source.DeleteSecret(ctx, "token"))

		_, err := source.GetSecret(ctx, "token")
		test.ErrorIs(t, err, secrets.ErrSecretNotFound)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.SecretNameKey: "token",
		})
		assertValueNeverObserved(t, obs, "hunter2")
	})

	T.Run("not found matches ErrSecretNotFound", func(t *testing.T) {
		t.Parallel()

		source, _, _ := newTestSource(t)

		err := source.DeleteSecret(context.Background(), "absent")
		must.Error(t, err)
		test.ErrorIs(t, err, secrets.ErrSecretNotFound)
		test.ErrorIs(t, err, gokeyring.ErrNotFound)
	})

	T.Run("store error passes through", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)
		storeErr := errors.New("no credential store on this machine")
		fake.err = storeErr

		err := source.DeleteSecret(context.Background(), "token")
		must.Error(t, err)
		test.ErrorIs(t, err, storeErr)
		test.False(t, errors.Is(err, secrets.ErrSecretNotFound))
	})

	T.Run("empty name is rejected without asking the store", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)

		err := source.DeleteSecret(context.Background(), "")
		must.Error(t, err)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
		test.EqOp(t, 0, fake.callCount())
	})

	T.Run("done context is returned without asking the store", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)

		err := source.DeleteSecret(canceledContext(), "token")
		must.Error(t, err)
		test.ErrorIs(t, err, context.Canceled)
		test.EqOp(t, 0, fake.callCount())
	})
}

func TestSecretSource_Close(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		source, fake, _ := newTestSource(t)

		must.NoError(t, source.Close())
		test.EqOp(t, 0, fake.callCount())
	})
}
