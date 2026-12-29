package redis

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/cache"
	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"

	"github.com/redis/go-redis/v9"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// stubCodec answers with whatever the test needs the cache to see.
type stubCodec struct {
	encodeErr error
	decodeErr error
}

func (c stubCodec) Encode(*example) ([]byte, error) { return []byte("x"), c.encodeErr }
func (c stubCodec) Decode([]byte) (*example, error) { return nil, c.decodeErr }

// buildCountingImpl builds a cache whose every redis command answers with err,
// behind a breaker that lets everything through and counts what it is told.
func buildCountingImpl(t *testing.T, codec cache.Codec[example], err error) (*Cache[example], *circuitbreakingmock.CircuitBreakerMock) {
	t.Helper()

	impl, client, cb, _ := buildTestImpl(t)
	impl.codec = codec

	cb.CannotProceedFunc = func() bool { return false }
	cb.SucceededFunc = func() {}
	cb.FailedFunc = func() {}

	client.GetFunc = func(context.Context, string) *redis.StringCmd { return redis.NewStringResult("x", err) }
	client.SetFunc = func(context.Context, string, any, time.Duration) *redis.StatusCmd {
		return redis.NewStatusResult("OK", err)
	}
	client.SetArgsFunc = func(context.Context, string, any, redis.SetArgs) *redis.StatusCmd {
		return redis.NewStatusResult("OK", err)
	}
	client.DelFunc = func(context.Context, ...string) *redis.IntCmd { return redis.NewIntResult(1, err) }
	client.MGetFunc = func(context.Context, ...string) *redis.SliceCmd {
		return redis.NewSliceResult([]any{"x"}, err)
	}
	client.EvalFunc = func(context.Context, string, []string, ...any) *redis.Cmd {
		return redis.NewCmdResult(int64(1), err)
	}
	client.ScanFunc = func(context.Context, uint64, string, int64) *redis.ScanCmd {
		return redis.NewScanCmdResult(nil, 0, err)
	}
	client.PingFunc = func(context.Context) *redis.StatusCmd { return redis.NewStatusResult("PONG", err) }

	return impl, cb
}

// operations is every method that consults the breaker.
var operations = map[string]func(context.Context, *Cache[example]) error{
	"Get": func(ctx context.Context, c *Cache[example]) error {
		_, err := c.Get(ctx, exampleKey)
		return err
	},
	"Set": func(ctx context.Context, c *Cache[example]) error { return c.Set(ctx, exampleKey, &example{}) },
	"SetIfPresent": func(ctx context.Context, c *Cache[example]) error {
		return c.SetIfPresent(ctx, exampleKey, &example{})
	},
	"Delete":         func(ctx context.Context, c *Cache[example]) error { return c.Delete(ctx, exampleKey) },
	"DeleteMany":     func(ctx context.Context, c *Cache[example]) error { return c.DeleteMany(ctx, []string{exampleKey}) },
	"DeleteByPrefix": func(ctx context.Context, c *Cache[example]) error { return c.DeleteByPrefix(ctx, exampleKey) },
	"Ping":           func(ctx context.Context, c *Cache[example]) error { return c.Ping(ctx) },
	"GetMany": func(ctx context.Context, c *Cache[example]) error {
		_, err := c.GetMany(ctx, []string{exampleKey})
		return err
	},
	"SetMany": func(ctx context.Context, c *Cache[example]) error {
		return c.SetMany(ctx, map[string]*example{exampleKey: {}})
	},
}

func TestCache_ReportsOneOutcomePerCall(T *testing.T) {
	T.Parallel()

	for name, call := range operations {
		for _, tc := range []struct {
			err      error
			name     string
			failures int
		}{
			{name: "canceled by the caller", err: context.Canceled},
			{name: "timed out", err: context.DeadlineExceeded, failures: 5},
			{name: "redis unreachable", err: errors.New("connection refused"), failures: 5},
		} {
			T.Run(name+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				impl, cb := buildCountingImpl(t, stubCodec{}, tc.err)

				for range 5 {
					must.ErrorIs(t, call(t.Context(), impl), tc.err)
				}

				test.SliceLen(t, 5, cb.CannotProceedCalls())
				test.SliceLen(t, tc.failures, cb.FailedCalls())
				test.SliceLen(t, 5-tc.failures, cb.SucceededCalls())
			})
		}
	}

	errCodec := errors.New("codec")

	for _, tc := range []struct {
		wantErr   error
		codec     stubCodec
		name      string
		operation string
	}{
		{name: "Get with a value that will not decode", operation: "Get", codec: stubCodec{decodeErr: errCodec}, wantErr: errCodec},
		{name: "Get with a nil value", operation: "Get", wantErr: cache.ErrNotFound},
		{name: "GetMany with a value that will not decode", operation: "GetMany", codec: stubCodec{decodeErr: errCodec}, wantErr: errCodec},
		{name: "Set with a value that will not encode", operation: "Set", codec: stubCodec{encodeErr: errCodec}, wantErr: errCodec},
		{name: "SetIfPresent with a value that will not encode", operation: "SetIfPresent", codec: stubCodec{encodeErr: errCodec}, wantErr: errCodec},
		{name: "SetMany with a value that will not encode", operation: "SetMany", codec: stubCodec{encodeErr: errCodec}, wantErr: errCodec},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			impl, cb := buildCountingImpl(t, tc.codec, nil)

			must.ErrorIs(t, operations[tc.operation](t.Context(), impl), tc.wantErr)

			test.SliceLen(t, 1, cb.CannotProceedCalls())
			test.SliceLen(t, 1, cb.SucceededCalls())
			test.SliceLen(t, 0, cb.FailedCalls())
		})
	}
}
