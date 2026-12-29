package routing_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/routing"

	"github.com/shoenig/test"
)

func TestSecurityHeaders_Middleware(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		expected map[string]string
		name     string
		headers  routing.SecurityHeaders
	}{
		{
			name:     "the zero value sends only nosniff",
			expected: map[string]string{"X-Content-Type-Options": "nosniff"},
		},
		{
			name:    "everything",
			headers: routing.SecurityHeaders{FrameOptions: routing.FrameOptionsDeny, HSTSMaxAge: time.Hour, HSTSIncludeSubdomains: true},
			expected: map[string]string{
				"X-Content-Type-Options":    "nosniff",
				"X-Frame-Options":           "DENY",
				"Strict-Transport-Security": "max-age=3600; includeSubDomains",
			},
		},
		{
			// max-age=0 would tell browsers to forget the host.
			name:     "less than a second of HSTS is none",
			headers:  routing.SecurityHeaders{HSTSMaxAge: time.Millisecond, HSTSIncludeSubdomains: true},
			expected: map[string]string{"X-Content-Type-Options": "nosniff"},
		},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := tc.headers.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			res := httptest.NewRecorder()
			h.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))

			for _, name := range []string{"X-Content-Type-Options", "X-Frame-Options", "Strict-Transport-Security"} {
				test.EqOp(t, tc.expected[name], res.Header().Get(name), test.Sprint(name))
			}
		})
	}

	T.Run("a handler can set its own value", func(t *testing.T) {
		t.Parallel()

		h := routing.SecurityHeaders{FrameOptions: routing.FrameOptionsDeny}.Middleware()(
			http.HandlerFunc(func(res http.ResponseWriter, _ *http.Request) {
				res.Header().Set("X-Frame-Options", routing.FrameOptionsSameOrigin)
			}))
		res := httptest.NewRecorder()
		h.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))

		test.Eq(t, []string{"SAMEORIGIN"}, res.Header().Values("X-Frame-Options"))
	})
}
