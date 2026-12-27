package grpc

import (
	"context"
	"crypto/tls"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"golang.org/x/net/http2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestWithServerOptions(T *testing.T) {
	T.Parallel()

	T.Run("repeated uses accumulate", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{
			WithServerOptions(grpc.MaxConcurrentStreams(1)),
			WithServerOptions(grpc.MaxConcurrentStreams(2), grpc.ConnectionTimeout(time.Second)),
		})

		test.SliceLen(t, 3, o.serverOptions)
	})
}

const holdMethod = "/platform.test.v1.Hold/Hold"

// newHoldServer builds a server with one streaming method, which stays open
// until its client goes away.
func newHoldServer(t *testing.T, cfg *Config, opts ...Option) *Server {
	t.Helper()

	desc := grpc.ServiceDesc{
		ServiceName: "platform.test.v1.Hold",
		HandlerType: (*any)(nil),
		Streams: []grpc.StreamDesc{{
			StreamName:    "Hold",
			ServerStreams: true,
			ClientStreams: true,
			Handler: func(_ any, stream grpc.ServerStream) error {
				// Tell the client the handler is running, then hold it open.
				if err := stream.SendMsg(new(wrapperspb.BytesValue)); err != nil {
					return err
				}
				<-stream.Context().Done()

				return stream.Context().Err()
			},
		}},
	}

	srv, err := NewGRPCServer(t.Context(), cfg, nil, nil,
		[]RegistrationFunc{func(s *grpc.Server) { s.RegisterService(&desc, struct{}{}) }}, opts...)
	must.NoError(t, err)

	return srv
}

func TestServer_maxConcurrentStreams(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		name  string
		opts  []Option
		limit int
	}{
		{name: "the default", limit: 250},
		{name: "a caller's lower limit", limit: 2, opts: []Option{WithServerOptions(grpc.MaxConcurrentStreams(2))}},
		{name: "a caller's higher limit", limit: 300, opts: []Option{WithServerOptions(grpc.MaxConcurrentStreams(300))}},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cc := dialEcho(t, serveEcho(t, newHoldServer(t, &Config{}, tc.opts...)))
			desc := &grpc.StreamDesc{ServerStreams: true, ClientStreams: true}

			for range tc.limit {
				stream, err := cc.NewStream(t.Context(), desc, holdMethod)
				must.NoError(t, err)
				must.NoError(t, stream.RecvMsg(new(wrapperspb.BytesValue)))
			}

			// The client honors the limit the server advertised, so one more
			// stream waits for a slot that never frees up.
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()

			_, err := cc.NewStream(ctx, desc, holdMethod)
			test.EqOp(t, codes.DeadlineExceeded, status.Code(err))
		})
	}
}

// pingIdleConnection opens an HTTP/2 connection with no RPC on it, sends ten
// pings the given interval apart, and reports the GOAWAY debug data if the
// server refuses them, or "" if it answers every one.
//
// It writes frames itself because grpc-go's client raises any ping interval
// under ten seconds to ten. It runs in a synctest bubble, over an in-memory
// listener, so the intervals take no real time.
func pingIdleConnection(t *testing.T, interval time.Duration, opts ...Option) string {
	t.Helper()

	srv := newHoldServer(t, &Config{}, opts...)
	lis := bufconn.Listen(1 << 16)

	served := make(chan struct{})
	go func() {
		defer close(served)

		_ = srv.grpcServer.Serve(lis)
	}()
	defer func() {
		srv.grpcServer.Stop()
		<-served
	}()

	conn, err := lis.DialContext(t.Context())
	must.NoError(t, err)
	_, err = io.WriteString(conn, http2.ClientPreface)
	must.NoError(t, err)

	framer := http2.NewFramer(conn, conn)
	must.NoError(t, framer.WriteSettings())

	// The server acknowledges the ping it refuses the connection over, and then
	// hangs up, so reading alongside the pings is what catches the GOAWAY.
	refusal := make(chan string, 1)
	acked := 0
	go func() {
		defer close(refusal)

		for {
			frame, readErr := framer.ReadFrame()
			if readErr != nil {
				return
			}

			switch f := frame.(type) {
			case *http2.GoAwayFrame:
				refusal <- string(f.DebugData())
				return
			case *http2.PingFrame:
				acked++
			}
		}
	}()

	const pings = 10
	for i := range pings {
		if err = framer.WritePing(false, [8]byte{byte(i)}); err != nil {
			break
		}

		time.Sleep(interval)
	}

	// Closing the connection ends the reader if the server never refused it.
	_ = conn.Close()

	reason := <-refusal
	if reason == "" {
		must.EqOp(t, pings, acked)
	}

	return reason
}

func TestServer_keepaliveEnforcement(T *testing.T) {
	T.Parallel()

	const refused = "too_many_pings"

	for _, tc := range []struct {
		name     string
		want     string
		opts     []Option
		interval time.Duration
	}{
		{name: "the default permits pings 31 seconds apart with no RPC in flight", interval: 31 * time.Second},
		{name: "the default refuses pings 29 seconds apart", interval: 29 * time.Second, want: refused},
		{
			name:     "a caller's policy replaces the default",
			interval: 29 * time.Second,
			opts: []Option{WithServerOptions(grpc.KeepaliveEnforcementPolicy(
				keepalive.EnforcementPolicy{MinTime: time.Second, PermitWithoutStream: true}))},
		},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				test.EqOp(t, tc.want, pingIdleConnection(t, tc.interval, tc.opts...))
			})
		})
	}
}

func TestServer_customCredentials(T *testing.T) {
	T.Parallel()

	// call reaches the server over the given client credentials.
	call := func(t *testing.T, addr string, creds credentials.TransportCredentials) error {
		t.Helper()

		cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(creds))
		must.NoError(t, err)
		t.Cleanup(func() { _ = cc.Close() })

		stream, err := cc.NewStream(t.Context(), &grpc.StreamDesc{ServerStreams: true, ClientStreams: true}, holdMethod)
		if err != nil {
			return err
		}

		return stream.RecvMsg(new(wrapperspb.BytesValue))
	}

	T.Run("mutual TLS replaces the config's credentials", func(t *testing.T) {
		t.Parallel()

		certFile, keyFile := generateTestTLSCerts(t)
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		must.NoError(t, err)

		// The config alone asks for no client certificate, so refusing a client
		// without one shows whose credentials are in use.
		addr := serveEcho(t, newHoldServer(t,
			&Config{TLSCertificateFile: certFile, TLSCertificateKeyFile: keyFile},
			WithServerOptions(grpc.Creds(credentials.NewTLS(&tls.Config{
				MinVersion:   tls.VersionTLS13,
				Certificates: []tls.Certificate{cert},
				ClientAuth:   tls.RequireAnyClientCert,
			})))))

		withCert := &tls.Config{InsecureSkipVerify: true, Certificates: []tls.Certificate{cert}}
		test.NoError(t, call(t, addr, credentials.NewTLS(withCert)))

		test.Error(t, call(t, addr, credentials.NewTLS(&tls.Config{InsecureSkipVerify: true})))
		test.Error(t, call(t, addr, insecure.NewCredentials()))
	})
}
