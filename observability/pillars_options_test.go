package observability

import (
	"net/http"
	"net/http/httptest"
	"testing"

	loggingcfg "github.com/primandproper/primitives-go/v3/observability/logging/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestWithLoggerOptions(T *testing.T) {
	T.Parallel()

	T.Run("reach the logger NewPillars builds", func(t *testing.T) {
		t.Parallel()

		var called bool
		cfg := &Config{Logging: loggingcfg.Config{Provider: loggingcfg.ProviderSlog}}

		pillars, err := cfg.NewPillars(t.Context(), nil, WithLoggerOptions(
			loggingcfg.WithRequestIDFunc(func(*http.Request) string {
				called = true
				return "req-123"
			}),
		))
		must.NoError(t, err)

		pillars.Logger.WithName("component").
			WithRequest(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))
		test.True(t, called)
	})
	T.Run("accumulate", func(t *testing.T) {
		t.Parallel()

		opt := loggingcfg.WithRequestIDFunc(nil)
		o := newPillarsOptions([]PillarsOption{WithLoggerOptions(opt), WithLoggerOptions(opt)})

		test.SliceLen(t, 2, o.logger)
	})
}
