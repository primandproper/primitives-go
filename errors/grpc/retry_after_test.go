package grpc

import (
	"context"
	"errors"
	"testing"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/retry"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
)

// throttled is a status asking the client to come back in delay.
func throttled(t *testing.T, delay time.Duration) error {
	t.Helper()

	st, err := status.New(codes.ResourceExhausted, "slow down").
		WithDetails(&errdetails.RetryInfo{RetryDelay: durationpb.New(delay)})
	must.NoError(t, err)

	return st.Err()
}

// decodeUnary returns what a client with the decoding interceptor gets for err.
func decodeUnary(t *testing.T, err error) error {
	t.Helper()

	return UnaryErrorDecodingInterceptor()(t.Context(), "/svc/Method", nil, nil, nil,
		func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error { return err })
}

func TestRetryAfterFromStatus(T *testing.T) {
	T.Parallel()

	T.Run("reads the detail", func(t *testing.T) {
		t.Parallel()

		delay, ok := RetryAfterFromStatus(throttled(t, 2*time.Second))
		test.True(t, ok)
		test.EqOp(t, 2*time.Second, delay)
	})

	T.Run("no hint", func(t *testing.T) {
		t.Parallel()

		for _, err := range []error{
			nil,
			errors.New("plain"),
			status.Error(codes.Unavailable, "down"),
			throttled(t, 0),
		} {
			_, ok := RetryAfterFromStatus(err)
			test.False(t, ok)
		}
	})
}

func TestUnaryErrorDecodingInterceptor_RetryAfter(T *testing.T) {
	T.Parallel()

	T.Run("a bare status exposes its hint and stays the status it was", func(t *testing.T) {
		t.Parallel()

		got := decodeUnary(t, throttled(t, 2*time.Second))

		delay, ok := retry.HintedDelay(got)
		test.True(t, ok)
		test.EqOp(t, 2*time.Second, delay)

		test.EqOp(t, codes.ResourceExhausted, status.Code(got))
		test.EqOp(t, "slow down", status.Convert(got).Message())
	})

	T.Run("the hint crosses the encoding interceptor", func(t *testing.T) {
		t.Parallel()

		for name, opts := range map[string][]Option{
			"without peer detail": nil,
			"with peer detail":    {WithPeerDetail()},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				refusal := errors.Join(throttled(t, 2*time.Second), platformerrors.ErrQuotaExhausted)

				_, sent := UnaryErrorEncodingInterceptor(opts...)(t.Context(), nil, &grpc.UnaryServerInfo{},
					func(context.Context, any) (any, error) { return nil, refusal })

				got := decodeUnary(t, sent)

				delay, ok := retry.HintedDelay(got)
				test.True(t, ok)
				test.EqOp(t, 2*time.Second, delay)
				test.EqOp(t, "slow down", status.Convert(got).Message())
				test.EqOp(t, len(opts) > 0, errors.Is(got, platformerrors.ErrQuotaExhausted))
			})
		}
	})
}
