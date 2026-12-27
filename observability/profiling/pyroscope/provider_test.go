package pyroscope

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/duration"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/profiling"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestNewProfilingProvider(T *testing.T) {
	T.Parallel()

	T.Run("with nil config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		logger := loggingnoop.NewLogger()

		p, err := NewProfilingProvider(ctx, nil, WithLogger(logger), WithServiceName("test-service"))
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
		test.Nil(t, p)
	})

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		logger := loggingnoop.NewLogger()
		cfg := &Config{
			ServerAddress: "http://localhost:99999",
			UploadRate:    duration.Duration(15 * time.Second),
		}

		p, err := NewProfilingProvider(ctx, cfg, WithLogger(logger), WithServiceName("test-service"))
		must.NoError(t, err)
		must.NotNil(t, p)

		must.NoError(t, p.Shutdown(ctx))
	})

	T.Run("with mutex and block profiles", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		logger := loggingnoop.NewLogger()
		cfg := &Config{
			ServerAddress:      "http://localhost:99999",
			UploadRate:         duration.Duration(15 * time.Second),
			EnableMutexProfile: true,
			EnableBlockProfile: true,
		}

		p, err := NewProfilingProvider(ctx, cfg, WithLogger(logger), WithServiceName("test-service"))
		must.NoError(t, err)
		must.NotNil(t, p)

		must.NoError(t, p.Shutdown(ctx))
	})

	T.Run("with tags", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		logger := loggingnoop.NewLogger()
		cfg := &Config{
			ServerAddress: "http://localhost:99999",
			UploadRate:    duration.Duration(15 * time.Second),
			Tags:          map[string]string{"env": "test", "region": "us-east-1"},
		}

		p, err := NewProfilingProvider(ctx, cfg, WithLogger(logger), WithServiceName("test-service"))
		must.NoError(t, err)
		must.NotNil(t, p)

		must.NoError(t, p.Shutdown(ctx))
	})
}

func TestNewProfilingProvider_OmittedOptions(T *testing.T) {
	T.Parallel()

	T.Run("no logger", func(t *testing.T) {
		t.Parallel()

		p, err := NewProfilingProvider(t.Context(), &Config{ServerAddress: "http://localhost:99999"}, WithServiceName("test-service"))
		must.NoError(t, err)

		test.NoError(t, p.Shutdown(t.Context()))
	})

	T.Run("no service name is an error", func(t *testing.T) {
		t.Parallel()

		p, err := NewProfilingProvider(t.Context(), &Config{ServerAddress: "http://localhost:99999"})
		test.Error(t, err)
		test.Nil(t, p)
	})
}

func TestUnverifiedHTTPClient(T *testing.T) {
	T.Parallel()

	T.Run("has a timeout", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, 30*time.Second, unverifiedHTTPClient().Timeout)
	})

	T.Run("accepts a self-signed certificate and does not follow redirects", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewTLSServer(http.RedirectHandler("/elsewhere", http.StatusFound))
		t.Cleanup(server.Close)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, http.NoBody)
		must.NoError(t, err)

		res, err := unverifiedHTTPClient().Do(req)
		must.NoError(t, err)
		must.NoError(t, res.Body.Close())

		test.EqOp(t, http.StatusFound, res.StatusCode)
	})
}

func TestProvider_Shutdown(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		logger := loggingnoop.NewLogger()
		cfg := &Config{
			ServerAddress: "http://localhost:99999",
			UploadRate:    duration.Duration(15 * time.Second),
		}

		p, err := NewProfilingProvider(ctx, cfg, WithLogger(logger), WithServiceName("test-service"))
		must.NoError(t, err)

		test.NoError(t, p.Shutdown(ctx))
	})
}

func TestProvider_Shutdown_StalledServer(T *testing.T) {
	T.Parallel()

	T.Run("returns when its context is done, and can be called again", func(t *testing.T) {
		t.Parallel()

		uploading := make(chan struct{}, 1)
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			select {
			case uploading <- struct{}{}:
			default:
			}
			<-release
		}))
		t.Cleanup(server.Close)

		unstall := sync.OnceFunc(func() { close(release) })
		t.Cleanup(unstall)

		p, err := NewProfilingProvider(t.Context(), &Config{ServerAddress: server.URL}, WithServiceName("test-service"))
		must.NoError(t, err)

		p.profiler.Flush(false)

		select {
		case <-uploading:
		case <-time.After(20 * time.Second):
			t.Fatal("no upload was started")
		}

		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()

		test.ErrorIs(t, p.Shutdown(ctx), context.DeadlineExceeded)

		unstall()
		test.NoError(t, p.Shutdown(t.Context()))
	})
}

func TestProvider_InterfaceCompliance(T *testing.T) {
	T.Parallel()

	T.Run("implements profiling.Provider", func(t *testing.T) {
		t.Parallel()

		var _ profiling.Provider = (*Provider)(nil)
	})
}
