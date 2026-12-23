package zap

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/keys"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestLogger_WithRequest_query(T *testing.T) {
	T.Parallel()

	// bufferedLogger is the production preset's JSON encoder writing to buf, so
	// the record is the one NewZapLogger would emit at info.
	bufferedLogger := func(buf *bytes.Buffer) *Logger {
		core := zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(buf), zapcore.DebugLevel)

		return &Logger{logger: zap.New(core), atomicLevel: zap.NewAtomicLevel()}
	}

	callback := func(t *testing.T) *http.Request {
		t.Helper()

		u, err := url.ParseRequestURI("https://example.com/cb?code=SECRET&state=xyz")
		must.NoError(t, err)

		return &http.Request{Method: http.MethodGet, URL: u}
	}

	assertKeysNotValues := func(t *testing.T, line []byte) {
		t.Helper()

		test.StrNotContains(t, string(line), "SECRET")
		test.StrNotContains(t, string(line), "xyz")

		var record map[string]any
		must.NoError(t, json.Unmarshal(line, &record))
		test.Eq(t, any([]any{"code", "state"}), record[keys.URLQueryKeysKey])
	}

	T.Run("records the parameter names and none of the values", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		bufferedLogger(&buf).WithRequest(callback(t)).Info("callback")

		assertKeysNotValues(t, buf.Bytes())
	})

	T.Run("and through the response's request", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		res := &http.Response{StatusCode: http.StatusFound, Request: callback(t)}
		bufferedLogger(&buf).WithResponse(res).Info("callback")

		assertKeysNotValues(t, buf.Bytes())
	})

	T.Run("a request with no query records no keys", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		bufferedLogger(&buf).
			WithRequest(&http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/cb"}}).
			Info("callback")

		test.StrNotContains(t, buf.String(), keys.URLQueryKeysKey)
	})
}
