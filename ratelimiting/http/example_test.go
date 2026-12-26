package http_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/primandproper/primitives-go/v3/ratelimiting"
	ratelimitinghttp "github.com/primandproper/primitives-go/v3/ratelimiting/http"
)

func ExampleNewMiddleware() {
	// One request per second, no burst, so the second request in a row is
	// refused and the limiter can say when to come back.
	limiter, err := ratelimiting.NewInMemoryRateLimiter(1, 1)
	if err != nil {
		panic(err)
	}
	defer limiter.Close()

	// Install this after the middleware that authenticates X-API-Key. Before it,
	// a client could send a new key, and get a new allowance, on every request.
	mw, err := ratelimitinghttp.NewMiddleware(limiter,
		ratelimitinghttp.FirstNonEmpty(
			ratelimitinghttp.KeyByHeader("X-API-Key"),
			ratelimitinghttp.KeyByRemoteAddr(),
		),
	)
	if err != nil {
		panic(err)
	}

	guarded := mw(http.HandlerFunc(func(res http.ResponseWriter, _ *http.Request) {
		res.WriteHeader(http.StatusOK)
	}))

	send := func() (int, string) {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/things", http.NoBody)
		req.Header.Set("X-API-Key", "sk_example")

		rec := httptest.NewRecorder()
		guarded.ServeHTTP(rec, req)

		return rec.Code, rec.Header().Get(ratelimitinghttp.RetryAfterHeader)
	}

	status, _ := send()
	fmt.Println(status)

	status, retryAfter := send()
	fmt.Println(status, retryAfter)

	// Output:
	// 200
	// 429 1
}
