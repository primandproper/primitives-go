package httpclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func bearerForTenant(ctx context.Context) (string, error) {
	return "Bearer " + tenantFrom(ctx), nil
}

func TestWithAuthorization(T *testing.T) {
	T.Parallel()

	T.Run("each tenant gets its own response from a cached client", func(t *testing.T) {
		t.Parallel()

		cases := map[string]struct {
			opts  []CacheOption
			calls int
		}{
			"not stored by default":  {calls: 4},
			"stored once per tenant": {opts: []CacheOption{WithCacheAuthorized(true)}, calls: 2},
		}

		for name, testCase := range cases {
			var calls int

			client := newClient(t,
				WithTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					calls++

					return withHeader(response(http.StatusOK, req.Header.Get("Authorization")), "Cache-Control", "max-age=60"), nil
				})),
				WithHTTPCache(cacheForTest(t), testCase.opts...),
				WithAuthorization(bearerForTenant),
			)

			for range 2 {
				for _, tenant := range []string{"a", "b"} {
					resp, err := get(withTenant(t.Context(), tenant), client, "https://api.example.com/me")
					must.NoError(t, err)
					test.EqOp(t, "Bearer "+tenant, readBody(t, resp))
				}
			}

			test.EqOp(t, testCase.calls, calls, test.Sprint(name))
		}
	})

	T.Run("the caller's request is not modified", func(t *testing.T) {
		t.Parallel()

		client := newClient(t,
			WithTransport(roundTripperFunc(func(*http.Request) (*http.Response, error) {
				return response(http.StatusOK, ""), nil
			})),
			WithAuthorization(bearerForTenant),
		)

		req := newRequest(t.Context(), http.MethodGet, cacheURL, nil)

		_, err := client.Transport.RoundTrip(req)
		must.NoError(t, err)
		test.EqOp(t, "", req.Header.Get("Authorization"))
	})

	T.Run("a request's own Authorization wins, and an empty credential sends none", func(t *testing.T) {
		t.Parallel()

		var sent []string

		base := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			sent = append(sent, req.Header.Values("Authorization")...)

			return response(http.StatusOK, ""), nil
		})

		req := newRequest(t.Context(), http.MethodGet, cacheURL, nil)
		req.Header.Set("Authorization", "Basic own")

		_, err := newClient(t, WithTransport(base), WithAuthorization(bearerForTenant)).Do(req)
		must.NoError(t, err)

		anonymous := newClient(t, WithTransport(base), WithAuthorization(func(context.Context) (string, error) { return "", nil }))

		_, err = get(t.Context(), anonymous, cacheURL)
		must.NoError(t, err)

		test.Eq(t, []string{"Basic own"}, sent)
	})

	T.Run("a credential that cannot be resolved sends nothing and closes the body", func(t *testing.T) {
		t.Parallel()

		boom := platformerrors.New("token endpoint is down")
		body := &trackedBody{Reader: strings.NewReader("body")}

		var calls int

		client := newClient(t,
			WithTransport(roundTripperFunc(func(*http.Request) (*http.Response, error) {
				calls++

				return response(http.StatusOK, ""), nil
			})),
			WithAuthorization(func(context.Context) (string, error) { return "", boom }),
		)

		_, err := post(t.Context(), client, cacheURL, body)
		test.ErrorIs(t, err, boom)
		test.EqOp(t, 0, calls)
		test.True(t, body.closed)
	})

	T.Run("a nil function is ignored", func(t *testing.T) {
		t.Parallel()

		client := newClient(t, WithTransport(stubRoundTripper{}), WithAuthorization(nil))

		_, ok := client.Transport.(stubRoundTripper)
		test.True(t, ok)
	})
}

func TestWithAuthorization_Redirects(T *testing.T) {
	T.Parallel()

	// echo answers with the credential it was sent, except that a "to" in
	// the query is a redirect to wherever it names.
	echo := func(t *testing.T) *httptest.Server {
		t.Helper()

		server := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			if to := req.URL.Query().Get("to"); to != "" {
				res.Header().Set("Location", to)
				res.WriteHeader(http.StatusFound)

				return
			}

			_, err := io.WriteString(res, req.Header.Get("Authorization"))
			test.NoError(t, err)
		}))
		t.Cleanup(server.Close)

		return server
	}

	T.Run("a redirect within the origin keeps the credential", func(t *testing.T) {
		t.Parallel()

		origin := echo(t)

		resp, err := get(withTenant(t.Context(), "a"), newClient(t, WithAuthorization(bearerForTenant), WithFollowRedirects(true)), origin.URL+"/?to=/landing")
		must.NoError(t, err)
		test.EqOp(t, "Bearer a", readBody(t, resp))
	})

	T.Run("a redirect to another origin does not receive it", func(t *testing.T) {
		t.Parallel()

		origin, elsewhere := echo(t), echo(t)

		client := newClient(t, WithAuthorization(bearerForTenant), WithFollowRedirects(true))

		resp, err := get(withTenant(t.Context(), "a"), client, origin.URL+"/?to="+elsewhere.URL+"/landing")
		must.NoError(t, err)
		test.EqOp(t, "", readBody(t, resp))
	})

	T.Run("nor does a later hop within that other origin", func(t *testing.T) {
		t.Parallel()

		origin, elsewhere := echo(t), echo(t)

		client := newClient(t, WithAuthorization(bearerForTenant), WithFollowRedirects(true))

		resp, err := get(withTenant(t.Context(), "a"), client, origin.URL+"/?to="+elsewhere.URL+"/%3Fto=/landing")
		must.NoError(t, err)
		test.EqOp(t, "", readBody(t, resp))
	})
}
