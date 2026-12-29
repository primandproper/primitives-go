package conformance

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	slogbackend "github.com/primandproper/primitives-go/v3/observability/logging/slog"
	"github.com/primandproper/primitives-go/v3/routing"
	"github.com/primandproper/primitives-go/v3/routing/backends/chi"
	"github.com/primandproper/primitives-go/v3/routing/backends/gin"
	"github.com/primandproper/primitives-go/v3/routing/backends/httprouter"
	"github.com/primandproper/primitives-go/v3/routing/backends/stdlib"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// TestBackend_RequestIDInLogs holds every backend to the default request ID
// function: a logger built with no options records the ID the backend assigned.
func TestBackend_RequestIDInLogs(T *testing.T) {
	T.Parallel()

	newBackends := map[string]func(logging.Logger) routing.Backend{
		"chi": func(l logging.Logger) routing.Backend {
			return chi.NewBackend(&chi.Config{ServiceName: "test"}, chi.WithLogger(l))
		},
		"stdlib": func(l logging.Logger) routing.Backend {
			return stdlib.NewBackend(&stdlib.Config{ServiceName: "test"}, stdlib.WithLogger(l))
		},
		"httprouter": func(l logging.Logger) routing.Backend {
			return httprouter.NewBackend(&httprouter.Config{ServiceName: "test"}, httprouter.WithLogger(l))
		},
		"gin": func(l logging.Logger) routing.Backend {
			return gin.NewBackend(&gin.Config{ServiceName: "test"}, gin.WithLogger(l))
		},
	}

	for _, impl := range implementations {
		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			logger := slogbackend.NewSlogLogger(logging.InfoLevel, slogbackend.WithWriter(&buf))

			newBackend, ok := newBackends[impl.name]
			must.True(t, ok)

			b := newBackend(logger)
			b.Handle(http.MethodGet, "/", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
				logger.WithName("handler").WithRequest(req).Info("handling")
			}))

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			req.Header.Set("X-Request-Id", "abc-123")
			b.Handler().ServeHTTP(httptest.NewRecorder(), req)

			logged := map[any]any{}
			for line := range bytes.Lines(buf.Bytes()) {
				var fields map[string]any
				must.NoError(t, json.Unmarshal(line, &fields))
				logged[fields["msg"]] = fields[keys.RequestIDKey]
			}

			test.Eq(t, any("abc-123"), logged["handling"])
			test.Eq(t, any("abc-123"), logged["response served"])
		})
	}
}
