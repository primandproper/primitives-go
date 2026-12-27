package grpc

import (
	"context"
	stderrors "errors"
	"fmt"
	"testing"

	"github.com/primandproper/primitives-go/v3/database"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const wireSecret = "postgres://admin:hunter2@db.internal/users"

// responseBytes is everything a client receives about a failed RPC that a
// server could have put text in: the status, serialized, and the metadata.
func responseBytes(t *testing.T, err error, mds ...metadata.MD) string {
	t.Helper()

	raw, marshalErr := proto.Marshal(status.Convert(err).Proto())
	must.NoError(t, marshalErr)

	return string(raw) + fmt.Sprint(mds)
}

func TestErrorEncodingInterceptors_peerDetail(T *testing.T) {
	T.Parallel()

	secretBearing := platformerrors.Wrap(
		platformerrors.Join(platformerrors.ErrPermissionDenied, platformerrors.Newf("dialing %s", wireSecret)),
		"querying users",
	)

	T.Run("the default keeps the chain off the wire", func(t *testing.T) {
		t.Parallel()

		client := serveHealthWith(t, secretBearing)

		var header, trailer metadata.MD
		_, err := client.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{}, grpc.Header(&header), grpc.Trailer(&trailer))
		must.Error(t, err)

		test.EqOp(t, codes.PermissionDenied, status.Code(err))
		test.SliceEmpty(t, status.Convert(err).Proto().GetDetails())

		received := responseBytes(t, err, header, trailer)
		test.StrNotContains(t, received, wireSecret)
		test.StrNotContains(t, received, ".go")
	})

	T.Run("the default keeps the chain off a stream too", func(t *testing.T) {
		t.Parallel()

		err := StreamErrorEncodingInterceptor()(nil, &mockServerStream{ctx: t.Context()}, &grpc.StreamServerInfo{},
			func(any, grpc.ServerStream) error { return secretBearing })
		must.Error(t, err)

		test.SliceEmpty(t, status.Convert(err).Proto().GetDetails())

		received := responseBytes(t, err)
		test.StrNotContains(t, received, wireSecret)
		test.StrNotContains(t, received, ".go")
	})

	T.Run("WithPeerDetail sends the whole chain and the client rebuilds the sentinel", func(t *testing.T) {
		t.Parallel()

		// A nil option is skipped rather than called.
		client := serveHealthWith(t, secretBearing, nil, WithPeerDetail())

		_, err := client.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
		must.Error(t, err)

		test.True(t, stderrors.Is(err, platformerrors.ErrPermissionDenied))
		test.EqOp(t, codes.PermissionDenied, status.Code(err))
		test.StrContains(t, err.Error(), wireSecret)

		// The same helper finds here what it does not find above, so the
		// assertions above are looking in the right place.
		received := responseBytes(t, err)
		test.StrContains(t, received, wireSecret)
		test.StrContains(t, received, ".go")
	})
}

func TestContextErrorMapping(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		err  error
		code codes.Code
	}{
		{err: context.Canceled, code: codes.Canceled},
		{err: context.DeadlineExceeded, code: codes.DeadlineExceeded},
	} {
		T.Run(tc.code.String(), func(t *testing.T) {
			t.Parallel()

			for _, err := range []error{tc.err, fmt.Errorf("querying users: %w", tc.err)} {
				test.EqOp(t, tc.code, MapToGRPC(err, codes.Unknown))

				_, unaryErr := UnaryErrorEncodingInterceptor()(t.Context(), nil, nil, failingHandler(err))
				test.EqOp(t, tc.code, status.Code(unaryErr))

				streamErr := StreamErrorEncodingInterceptor()(nil, &mockServerStream{ctx: t.Context()}, nil,
					func(any, grpc.ServerStream) error { return err })
				test.EqOp(t, tc.code, status.Code(streamErr))
			}
		})
	}

	T.Run("a platform sentinel joined to a context error answers for itself", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, codes.AlreadyExists,
			MapToGRPC(platformerrors.Join(context.Canceled, database.ErrUserAlreadyExists), codes.Unknown))
	})

	T.Run("a registered sentinel joined to a context error answers for itself", func(t *testing.T) {
		t.Parallel()

		sentinel := platformerrors.New("grpc-context-test-error")
		RegisterGRPCErrorMapper(testGRPCMapper{err: sentinel, code: codes.FailedPrecondition})

		for _, ctxErr := range []error{context.Canceled, context.DeadlineExceeded} {
			for _, err := range []error{
				platformerrors.Join(ctxErr, sentinel),
				fmt.Errorf("%w: %w", sentinel, ctxErr),
			} {
				test.EqOp(t, codes.FailedPrecondition, MapToGRPC(err, codes.Unknown))

				_, unaryErr := UnaryErrorEncodingInterceptor()(t.Context(), nil, nil, failingHandler(err))
				test.EqOp(t, codes.FailedPrecondition, status.Code(unaryErr))
			}
		}
	})
}
