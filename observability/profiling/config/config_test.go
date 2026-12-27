package profilingcfg

import (
	"net"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/duration"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/profiling/pprof"
	"github.com/primandproper/primitives-go/v3/observability/profiling/pyroscope"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("valid empty provider", func(t *testing.T) {
		t.Parallel()
		c := &Config{Provider: ""}
		test.NoError(t, c.ValidateWithContext(t.Context()))
	})

	T.Run("valid pprof provider", func(t *testing.T) {
		t.Parallel()
		c := &Config{
			Provider: ProviderPprof,
			Pprof:    &pprof.Config{Port: 6060},
		}
		test.NoError(t, c.ValidateWithContext(t.Context()))
	})

	T.Run("valid pyroscope provider", func(t *testing.T) {
		t.Parallel()
		c := &Config{
			Provider: ProviderPyroscope,
			Pyroscope: &pyroscope.Config{
				ServerAddress: "http://localhost:4040",
				UploadRate:    1,
			},
		}
		test.NoError(t, c.ValidateWithContext(t.Context()))
	})

	T.Run("invalid provider string", func(t *testing.T) {
		t.Parallel()
		c := &Config{Provider: "invalid"}
		test.Error(t, c.ValidateWithContext(t.Context()))
	})

	T.Run("pyroscope provider without config", func(t *testing.T) {
		t.Parallel()
		c := &Config{Provider: ProviderPyroscope}
		test.Error(t, c.ValidateWithContext(t.Context()))
	})

	T.Run("pprof config present with empty provider is invalid", func(t *testing.T) {
		t.Parallel()
		c := &Config{
			Provider: "",
			Pprof:    &pprof.Config{Port: 6060},
		}
		test.Error(t, c.ValidateWithContext(t.Context()))
	})

	T.Run("pyroscope config present with pprof provider is invalid", func(t *testing.T) {
		t.Parallel()
		c := &Config{
			Provider: ProviderPprof,
			Pyroscope: &pyroscope.Config{
				ServerAddress: "http://localhost:4040",
				UploadRate:    1,
			},
		}
		test.Error(t, c.ValidateWithContext(t.Context()))
	})
}

func TestConfig_NewProfilingProvider(T *testing.T) {
	T.Parallel()

	logger := loggingnoop.NewLogger()

	T.Run("default provider returns noop", func(t *testing.T) {
		t.Parallel()
		c := &Config{Provider: ""}
		p, err := c.NewProfilingProvider(t.Context(), WithLogger(logger))
		must.NoError(t, err)
		test.NotNil(t, p)
	})

	// A typo used to disable profiling in a way indistinguishable from choosing to.
	T.Run("unknown provider is an error", func(t *testing.T) {
		t.Parallel()
		c := &Config{Provider: "unknown"}
		p, err := c.NewProfilingProvider(t.Context(), WithLogger(logger))
		test.ErrorIs(t, err, errors.ErrUnknownProvider)
		test.Nil(t, p)
	})

	T.Run("the noop provider returns noop", func(t *testing.T) {
		t.Parallel()
		c := &Config{Provider: ProviderNoop}
		p, err := c.NewProfilingProvider(t.Context(), WithLogger(logger))
		must.NoError(t, err)
		test.NotNil(t, p)
	})

	T.Run("pprof with config", func(t *testing.T) {
		t.Parallel()

		// Building the provider binds the port, so take one that is free.
		listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
		must.NoError(t, err)
		must.NoError(t, listener.Close())

		c := &Config{
			Provider: ProviderPprof,
			Pprof:    &pprof.Config{Port: uint16(listener.Addr().(*net.TCPAddr).Port)},
		}
		p, err := c.NewProfilingProvider(t.Context(), WithLogger(logger))
		must.NoError(t, err)
		test.NotNil(t, p)
		must.NoError(t, p.Shutdown(t.Context()))
	})

	// Naming pyroscope and configuring nothing used to yield the noop provider:
	// profiling silently off for exactly the deployment that asked for it.
	T.Run("pyroscope with nil config is refused", func(t *testing.T) {
		t.Parallel()
		c := &Config{Provider: ProviderPyroscope}
		p, err := c.NewProfilingProvider(t.Context(), WithLogger(logger))
		test.Nil(t, p)
		test.Error(t, err)
	})

	T.Run("pyroscope with config sets default upload rate", func(t *testing.T) {
		t.Parallel()
		c := &Config{
			Provider:    ProviderPyroscope,
			ServiceName: "test-service",
			Pyroscope: &pyroscope.Config{
				ServerAddress: "http://localhost:4040",
			},
		}
		p, err := c.NewProfilingProvider(t.Context(), WithLogger(logger))
		must.NoError(t, err)
		test.NotNil(t, p)
		must.NoError(t, p.Shutdown(t.Context()))

		// The default reached the provider through the constructor's copy; the
		// caller's config, and the block it points at, are as written.
		test.EqOp(t, 15*time.Second, c.WithDefaults().Pyroscope.UploadRate.Duration())
		test.EqOp(t, time.Duration(0), c.Pyroscope.UploadRate.Duration())
	})

	T.Run("pprof with no block uses the default address and port and leaves the config alone", func(t *testing.T) {
		t.Parallel()
		c := &Config{Provider: ProviderPprof}

		resolved := c.WithDefaults()
		must.NotNil(t, resolved.Pprof)
		test.EqOp(t, pprof.DefaultAddress, resolved.Pprof.Address)
		test.EqOp(t, uint16(pprof.DefaultPort), resolved.Pprof.Port)

		must.NoError(t, c.ValidateWithContext(t.Context()))
		test.Nil(t, c.Pprof)
	})

	T.Run("pyroscope with non-default upload rate", func(t *testing.T) {
		t.Parallel()
		c := &Config{
			Provider:    ProviderPyroscope,
			ServiceName: "test-service",
			Pyroscope: &pyroscope.Config{
				ServerAddress: "http://localhost:4040",
				UploadRate:    duration.Duration(5 * time.Second),
			},
		}
		p, err := c.NewProfilingProvider(t.Context(), WithLogger(logger))
		must.NoError(t, err)
		test.NotNil(t, p)
		test.EqOp(t, 5*time.Second, c.Pyroscope.UploadRate.Duration())
		must.NoError(t, p.Shutdown(t.Context()))
	})
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("defaults only the selected provider", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			Provider:  ProviderPprof,
			Pyroscope: &pyroscope.Config{},
			Pprof:     &pprof.Config{},
		}.WithDefaults()

		test.EqOp(t, uint16(pprof.DefaultPort), cfg.Pprof.Port)
		test.EqOp(t, time.Duration(0), cfg.Pyroscope.UploadRate.Duration())
	})

	T.Run("never writes through the caller's pointers", func(t *testing.T) {
		t.Parallel()

		block := &pyroscope.Config{ServerAddress: "http://localhost:4040"}
		cfg := Config{Provider: ProviderPyroscope, Pyroscope: block}

		resolved := cfg.WithDefaults()

		test.EqOp(t, pyroscope.DefaultUploadRate, resolved.Pyroscope.UploadRate.Duration())
		test.EqOp(t, time.Duration(0), block.UploadRate.Duration())
		test.True(t, cfg.Pyroscope == block)
	})

	T.Run("noop has nothing to default", func(t *testing.T) {
		t.Parallel()

		cfg := Config{Provider: ProviderNoop}

		test.Eq(t, cfg, cfg.WithDefaults())
	})
}

func TestConfig_ValidateWithContext_LeavesTheConfigAlone(t *testing.T) {
	t.Parallel()

	empty := &pprof.Config{}
	cfg := &Config{Provider: ProviderNoop, Pprof: empty, Pyroscope: &pyroscope.Config{}}

	must.NoError(t, cfg.ValidateWithContext(t.Context()))

	// The unconfigured blocks were released in validation's copy, not here.
	test.True(t, cfg.Pprof == empty)
	test.NotNil(t, cfg.Pyroscope)
}
