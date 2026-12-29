package routingcfg

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/encoding"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/routing"
	"github.com/primandproper/primitives-go/v3/routing/backends/chi"
	"github.com/primandproper/primitives-go/v3/routing/backends/gin"
	"github.com/primandproper/primitives-go/v3/routing/backends/httprouter"
	"github.com/primandproper/primitives-go/v3/routing/backends/stdlib"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func testEncoder() encoding.ServerEncoderDecoder {
	return encoding.NewServerEncoderDecoder(encoding.ContentTypeJSON)
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	configured := []struct {
		cfg      *Config
		provider string
	}{
		{provider: ProviderChi, cfg: &Config{Provider: ProviderChi, Chi: &chi.Config{ServiceName: "svc"}}},
		{provider: ProviderStdlib, cfg: &Config{Provider: ProviderStdlib, Stdlib: &stdlib.Config{ServiceName: "svc"}}},
		{provider: ProviderHTTPRouter, cfg: &Config{Provider: ProviderHTTPRouter, HTTPRouter: &httprouter.Config{ServiceName: "svc"}}},
		{provider: ProviderGin, cfg: &Config{Provider: ProviderGin, Gin: &gin.Config{ServiceName: "svc"}}},
	}

	for _, tc := range configured {
		T.Run(tc.provider+" is a valid provider when its backend is configured", func(t *testing.T) {
			t.Parallel()

			test.NoError(t, tc.cfg.ValidateWithContext(t.Context()))
		})
	}

	// Every backend requires a ServiceName, and naming one without configuring
	// it used to validate clean and then run with an empty service name on all
	// of its spans.
	for _, provider := range []string{ProviderChi, ProviderStdlib, ProviderHTTPRouter, ProviderGin} {
		T.Run(provider+" is refused when its backend is not configured", func(t *testing.T) {
			t.Parallel()

			cfg := &Config{Provider: provider}
			test.Error(t, cfg.ValidateWithContext(t.Context()))
		})
	}

	// Dispatch has always normalized; validation used to compare the raw string,
	// so a provider spelled with capitals reached neither.
	T.Run("a provider is matched case- and space-insensitively", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: " Chi ", Chi: &chi.Config{ServiceName: "svc"}}
		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("a trusted proxy hop count must not be negative", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderChi, Chi: &chi.Config{ServiceName: "svc"}, TrustedProxyHops: 2}
		test.NoError(t, cfg.ValidateWithContext(t.Context()))

		cfg.TrustedProxyHops = -1
		test.Error(t, cfg.ValidateWithContext(t.Context()))

		backend, err := NewBackend(t.Context(), cfg)
		test.Nil(t, backend)
		test.Error(t, err)
	})

	T.Run("a request body bound must not be negative", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderChi, Chi: &chi.Config{ServiceName: "svc"}, MaxRequestBody: new(int64(0))}
		test.NoError(t, cfg.ValidateWithContext(t.Context()))

		cfg.MaxRequestBody = new(int64(-1))
		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("a request timeout must not be negative", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderChi, Chi: &chi.Config{ServiceName: "svc"}, RequestTimeout: new(config.Duration(0))}
		test.NoError(t, cfg.ValidateWithContext(t.Context()))

		cfg.RequestTimeout = new(config.Duration(-time.Second))
		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("the security headers are validated", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderChi, Chi: &chi.Config{ServiceName: "svc"}}

		cfg.SecurityHeaders = SecurityHeadersConfig{FrameOptions: routing.FrameOptionsSameOrigin, HSTSMaxAge: new(config.Duration(0))}
		test.NoError(t, cfg.ValidateWithContext(t.Context()))

		cfg.SecurityHeaders = SecurityHeadersConfig{FrameOptions: "ALLOWALL"}
		test.Error(t, cfg.ValidateWithContext(t.Context()))

		cfg.SecurityHeaders = SecurityHeadersConfig{HSTSMaxAge: new(config.Duration(-time.Second))}
		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with invalid provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider: "bogus",
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})
}

func TestNewBackend(T *testing.T) {
	T.Parallel()

	cases := []struct {
		cfg  *Config
		name string
	}{
		{name: "chi", cfg: &Config{Provider: ProviderChi, Chi: &chi.Config{ServiceName: "chi"}}},
		{name: "stdlib", cfg: &Config{Provider: ProviderStdlib, Stdlib: &stdlib.Config{ServiceName: "stdlib"}}},
		{name: "httprouter", cfg: &Config{Provider: ProviderHTTPRouter, HTTPRouter: &httprouter.Config{ServiceName: "httprouter"}}},
		{name: "gin", cfg: &Config{Provider: ProviderGin, Gin: &gin.Config{ServiceName: "gin"}}},
	}

	for _, tc := range cases {
		T.Run("with "+tc.name+" provider", func(t *testing.T) {
			t.Parallel()

			backend, err := NewBackend(t.Context(), tc.cfg)
			must.NoError(t, err)
			test.NotNil(t, backend)
		})
	}

	T.Run("with unknown provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: "bogus",
		}

		backend, err := NewBackend(t.Context(), cfg)
		test.Nil(t, backend)
		test.ErrorIs(t, err, platformerrors.ErrUnknownProvider)
	})
}

func TestNewRouter(T *testing.T) {
	T.Parallel()

	T.Run("with chi provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderChi,
			Chi:      &chi.Config{ServiceName: t.Name()},
		}

		router, err := NewRouter(t.Context(), cfg, testEncoder())
		must.NoError(t, err)
		test.NotNil(t, router)
	})

	T.Run("with unknown provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: "bogus",
		}

		router, err := NewRouter(t.Context(), cfg, testEncoder())
		test.Nil(t, router)
		test.ErrorIs(t, err, platformerrors.ErrUnknownProvider)
	})
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("bounds request bodies when nothing was said", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}
		resolved := cfg.WithDefaults()

		must.NotNil(t, resolved.MaxRequestBody)
		test.EqOp(t, routing.DefaultMaxRequestBody, *resolved.MaxRequestBody)
		test.Nil(t, cfg.MaxRequestBody)
	})

	T.Run("sets the request timeout and security headers without enabling them", func(t *testing.T) {
		t.Parallel()

		resolved := Config{}.WithDefaults()

		must.NotNil(t, resolved.RequestTimeout)
		test.EqOp(t, routing.DefaultRequestTimeout, resolved.RequestTimeout.Duration())
		must.NotNil(t, resolved.SecurityHeaders.HSTSMaxAge)
		test.EqOp(t, DefaultHSTSMaxAge, resolved.SecurityHeaders.HSTSMaxAge.Duration())
		test.EqOp(t, routing.FrameOptionsDeny, resolved.SecurityHeaders.FrameOptions)
		test.False(t, resolved.SecurityHeaders.Enabled)
	})

	T.Run("keeps an explicit zero", func(t *testing.T) {
		t.Parallel()

		resolved := Config{
			MaxRequestBody:  new(int64(0)),
			RequestTimeout:  new(config.Duration(0)),
			SecurityHeaders: SecurityHeadersConfig{HSTSMaxAge: new(config.Duration(0))},
		}.WithDefaults()

		must.NotNil(t, resolved.RequestTimeout)
		test.EqOp(t, 0, resolved.RequestTimeout.Duration())
		must.NotNil(t, resolved.SecurityHeaders.HSTSMaxAge)
		test.EqOp(t, 0, resolved.SecurityHeaders.HSTSMaxAge.Duration())
		must.NotNil(t, resolved.MaxRequestBody)
		test.EqOp(t, int64(0), *resolved.MaxRequestBody)
	})
}

// TestMaxRequestBody covers both ways a router is built from a Config, since each
// has to pass the bound on.
func TestMaxRequestBody(T *testing.T) {
	T.Parallel()

	type input struct {
		Name string `json:"name"`
	}

	builders := map[string]func(t *testing.T, cfg *Config) *routing.Router{
		"NewRouter": func(t *testing.T, cfg *Config) *routing.Router {
			t.Helper()

			router, err := NewRouter(t.Context(), cfg, testEncoder())
			must.NoError(t, err)

			return router
		},
		"RegisterRouter": func(t *testing.T, cfg *Config) *routing.Router {
			t.Helper()

			i := do.New()
			do.ProvideValue(i, t.Context())
			do.ProvideValue(i, cfg)
			do.ProvideValue(i, testEncoder())
			RegisterRouter(i)

			router, err := do.Invoke[*routing.Router](i)
			must.NoError(t, err)

			return router
		},
	}

	overDefault := int(routing.DefaultMaxRequestBody) + 1

	cases := []struct {
		bound    *int64
		name     string
		size     int
		expected int
	}{
		{name: "unset, over the default", size: overDefault, expected: http.StatusRequestEntityTooLarge},
		{name: "zero is no bound", bound: new(int64(0)), size: overDefault, expected: http.StatusCreated},
		{name: "over the configured bound", bound: new(int64(16)), size: 64, expected: http.StatusRequestEntityTooLarge},
		{name: "within the configured bound", bound: new(int64(1 << 10)), size: 64, expected: http.StatusCreated},
	}

	for builder, build := range builders {
		for _, tc := range cases {
			T.Run(builder+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				router := build(t, &Config{Provider: ProviderChi, Chi: &chi.Config{ServiceName: "svc"}, MaxRequestBody: tc.bound})
				routing.Post(router, "/things", func(context.Context, input) (routing.Empty, error) {
					return routing.Empty{}, nil
				})
				must.NoError(t, router.Err())

				rec := httptest.NewRecorder()
				router.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/things",
					strings.NewReader(`{"name":"`+strings.Repeat("a", tc.size)+`"}`)))

				test.EqOp(t, tc.expected, rec.Code)
			})
		}
	}

	T.Run("RegisterRouter refuses a nil config", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue[*Config](i, nil)
		do.ProvideValue(i, testEncoder())
		RegisterRouter(i)

		_, err := do.Invoke[*routing.Router](i)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})
}
