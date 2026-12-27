package zap

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/primandproper/primitives-go/v3/internal/requestid"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// loggerTo builds a Logger through its constructor that writes JSON lines to w.
func loggerTo(t *testing.T, w io.Writer, opts ...Option) *Logger {
	t.Helper()

	l, err := NewZapLogger(logging.InfoLevel, opts...)
	must.NoError(t, err)

	// zap has no writer option, so its core is swapped for one that writes to w.
	core := zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(w), zapcore.InfoLevel)
	l.logger = l.logger.WithOptions(zap.WrapCore(func(zapcore.Core) zapcore.Core { return core }))

	return l
}

func TestWithRequestIDFunc(T *testing.T) {
	T.Parallel()

	fromHeader := WithRequestIDFunc(func(req *http.Request) string { return req.Header.Get("X-Custom-Id") })

	for name, tc := range map[string]struct {
		expected any
		opts     []Option
	}{
		"the option's function is used":    {opts: []Option{fromHeader}, expected: "from-header"},
		"the default reads the context":    {expected: "from-context"},
		"a nil function means the default": {opts: []Option{fromHeader, nil, WithRequestIDFunc(nil)}, expected: "from-context"},
		"an empty ID is not logged":        {opts: []Option{WithRequestIDFunc(func(*http.Request) string { return "" })}},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequestWithContext(requestid.WithID(t.Context(), "from-context"), http.MethodGet, "/path", http.NoBody)
			req.Header.Set("X-Custom-Id", "from-header")

			var buf bytes.Buffer
			root := loggerTo(t, &buf, tc.opts...)

			for derivation, derived := range map[string]logging.Logger{
				"root":         root,
				"WithName":     root.WithName("component"),
				"WithValue":    root.WithValue("key", "value"),
				"WithValues":   root.WithValues(map[string]any{"key": "value"}),
				"WithError":    root.WithError(io.EOF),
				"WithSpan":     root.WithSpan(nil),
				"WithRequest":  root.WithRequest(nil),
				"WithResponse": root.WithResponse(nil),
				"Clone":        root.Clone(),
			} {
				for _, logger := range []logging.Logger{
					derived.WithRequest(req),
					derived.WithResponse(&http.Response{Request: req}),
				} {
					buf.Reset()
					logger.Info("hello")

					var line map[string]any
					must.NoError(t, json.Unmarshal(buf.Bytes(), &line))
					test.Eq(t, tc.expected, line[keys.RequestIDKey], test.Sprint(derivation))
				}
			}
		})
	}
}

func TestLogger_ConcurrentUse(T *testing.T) {
	T.Parallel()

	root := loggerTo(T, io.Discard, WithRequestIDFunc(func(*http.Request) string { return "req-123" }))

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			req := httptest.NewRequestWithContext(T.Context(), http.MethodGet, "/path", http.NoBody)
			loggerTo(T, io.Discard).WithName("built").WithRequest(req).Info("hello")
			root.WithName("derived").WithRequest(req).Info("hello")
		})
	}

	wg.Wait()
}
