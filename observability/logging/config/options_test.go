package loggingcfg

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/logging/otelgrpc"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestWithRequestIDFunc(T *testing.T) {
	T.Parallel()

	for _, provider := range []string{ProviderZerolog, ProviderZap, ProviderSlog, ProviderOtelSlog} {
		T.Run(provider, func(t *testing.T) {
			t.Parallel()

			cfg := &Config{Provider: provider, ServiceName: "test"}
			if provider == ProviderOtelSlog {
				cfg.OtelSlog = &otelgrpc.Config{CollectorEndpoint: "localhost:4317", Insecure: true}
			}

			var calls int
			opt := WithRequestIDFunc(func(*http.Request) string {
				calls++
				return "req-123"
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

			built, err := NewLogger(t.Context(), cfg, nil, opt)
			must.NoError(t, err)
			built.WithName("component").WithRequest(req)
			test.EqOp(t, 1, calls)

			i := do.New()
			do.ProvideValue(i, t.Context())
			do.ProvideValue(i, cfg)
			RegisterLogger(i, opt)

			registered, err := do.Invoke[logging.Logger](i)
			must.NoError(t, err)
			registered.WithName("component").WithRequest(req)
			test.EqOp(t, 2, calls)
		})
	}
}
