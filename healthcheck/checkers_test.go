package healthcheck

import (
	"context"
	"errors"
	"testing"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

var errStub = errors.New("stub error")

func TestNewDatabaseChecker(T *testing.T) {
	T.Parallel()

	T.Run("ready", func(t *testing.T) {
		t.Parallel()

		client := &mockDBClient{ready: true}
		checker, err := NewDatabaseChecker("postgres", client)
		must.NoError(t, err)
		ctx := context.Background()

		test.EqOp(t, "postgres", checker.Name())
		err = checker.Check(ctx)
		must.NoError(t, err)
	})

	T.Run("not ready", func(t *testing.T) {
		t.Parallel()

		client := &mockDBClient{ready: false}
		checker, err := NewDatabaseChecker("postgres", client)
		must.NoError(t, err)
		ctx := context.Background()

		err = checker.Check(ctx)
		must.Error(t, err)
	})

	T.Run("nil client", func(t *testing.T) {
		t.Parallel()

		checker, err := NewDatabaseChecker("postgres", nil)
		test.Nil(t, checker)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})

	T.Run("typed-nil client", func(t *testing.T) {
		t.Parallel()

		var client *mockDBClient

		checker, err := NewDatabaseChecker("postgres", client)
		test.Nil(t, checker)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})
}

type mockDBClient struct {
	ready bool
}

func (m *mockDBClient) IsReady(ctx context.Context) bool {
	return m.ready
}

func TestNewCacheChecker(T *testing.T) {
	T.Parallel()

	T.Run("ready", func(t *testing.T) {
		t.Parallel()

		client := &mockCacheClient{err: nil}
		checker, err := NewCacheChecker("redis", client)
		must.NoError(t, err)
		ctx := context.Background()

		test.EqOp(t, "redis", checker.Name())
		err = checker.Check(ctx)
		must.NoError(t, err)
	})

	T.Run("not ready", func(t *testing.T) {
		t.Parallel()

		client := &mockCacheClient{err: errStub}
		checker, err := NewCacheChecker("redis", client)
		must.NoError(t, err)
		ctx := context.Background()

		err = checker.Check(ctx)
		must.Error(t, err)
	})

	T.Run("nil client", func(t *testing.T) {
		t.Parallel()

		checker, err := NewCacheChecker("redis", nil)
		test.Nil(t, checker)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})

	T.Run("typed-nil client", func(t *testing.T) {
		t.Parallel()

		var client *mockCacheClient

		checker, err := NewCacheChecker("redis", client)
		test.Nil(t, checker)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})
}

type mockCacheClient struct {
	err error
}

func (m *mockCacheClient) Ping(ctx context.Context) error {
	return m.err
}

func TestNewMessageQueueChecker(T *testing.T) {
	T.Parallel()

	T.Run("ready", func(t *testing.T) {
		t.Parallel()

		client := &mockMQClient{err: nil}
		checker, err := NewMessageQueueChecker("redis", client)
		must.NoError(t, err)
		ctx := context.Background()

		test.EqOp(t, "redis", checker.Name())
		err = checker.Check(ctx)
		must.NoError(t, err)
	})

	T.Run("not ready", func(t *testing.T) {
		t.Parallel()

		client := &mockMQClient{err: errStub}
		checker, err := NewMessageQueueChecker("redis", client)
		must.NoError(t, err)
		ctx := context.Background()

		err = checker.Check(ctx)
		must.Error(t, err)
	})

	T.Run("nil client", func(t *testing.T) {
		t.Parallel()

		checker, err := NewMessageQueueChecker("redis", nil)
		test.Nil(t, checker)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})

	T.Run("typed-nil client", func(t *testing.T) {
		t.Parallel()

		var client *mockMQClient

		checker, err := NewMessageQueueChecker("redis", client)
		test.Nil(t, checker)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})
}

type mockMQClient struct {
	err error
}

func (m *mockMQClient) Ping(ctx context.Context) error {
	return m.err
}
