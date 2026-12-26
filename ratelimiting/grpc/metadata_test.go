package grpc

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/ratelimiting"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// TestInterceptor_Metadata goes through a real server and client, because
// whether header metadata survives a refusal is up to the transport.
func TestInterceptor_Metadata(T *testing.T) {
	T.Parallel()

	// call makes one RPC guarded by limiter and returns its header metadata.
	call := func(t *testing.T, limiter ratelimiting.RateLimiter) (metadata.MD, error) {
		t.Helper()

		interceptor, err := NewUnaryServerInterceptor(limiter, staticKey("caller"))
		must.NoError(t, err)

		listener := bufconn.Listen(1 << 16)
		srv := grpc.NewServer(grpc.UnaryInterceptor(interceptor))
		healthpb.RegisterHealthServer(srv, health.NewServer())

		go func() { _ = srv.Serve(listener) }()
		t.Cleanup(srv.Stop)

		conn, err := grpc.NewClient("passthrough:///bufconn",
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return listener.DialContext(ctx)
			}))
		must.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })

		var header metadata.MD
		_, err = healthpb.NewHealthClient(conn).Check(t.Context(), &healthpb.HealthCheckRequest{}, grpc.Header(&header))

		return header, err
	}

	T.Run("a refusal carries the metadata and RetryInfo", func(t *testing.T) {
		t.Parallel()

		header, err := call(t, deciding(ratelimiting.Decision{
			Limit:      10,
			RetryAfter: 30 * time.Second,
			ResetAt:    time.Now().Add(time.Hour),
		}))
		must.EqOp(t, codes.ResourceExhausted, status.Code(err))

		test.Eq(t, []string{"10"}, header.Get(RateLimitLimitMetadata))
		test.Eq(t, []string{"0"}, header.Get(RateLimitRemainingMetadata))
		// One value, and a duration rather than a timestamp.
		reset := header.Get(RateLimitResetMetadata)
		must.SliceLen(t, 1, reset)
		seconds, parseErr := time.ParseDuration(reset[0] + "s")
		must.NoError(t, parseErr)
		test.LessEq(t, time.Hour, seconds)
		test.Greater(t, 59*time.Minute, seconds)

		info := retryInfo(t, err)
		must.NotNil(t, info)
		test.EqOp(t, 30*time.Second, info.GetRetryDelay().AsDuration())
	})

	T.Run("an allowed RPC carries the metadata", func(t *testing.T) {
		t.Parallel()

		header, err := call(t, deciding(ratelimiting.Decision{Allowed: true, Limit: 10, Remaining: 9}))
		must.NoError(t, err)

		test.Eq(t, []string{"10"}, header.Get(RateLimitLimitMetadata))
		test.Eq(t, []string{"9"}, header.Get(RateLimitRemainingMetadata))
		// The limiter could not say when it resets.
		test.SliceEmpty(t, header.Get(RateLimitResetMetadata))
	})

	T.Run("a limiter that states no limit sends none", func(t *testing.T) {
		t.Parallel()

		header, err := call(t, alwaysAllow())
		must.NoError(t, err)
		test.SliceEmpty(t, header.Get(RateLimitLimitMetadata))
	})
}
