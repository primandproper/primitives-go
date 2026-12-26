package httpclient

import (
	"errors"
	"io"
	"math"
	"net/http"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// endlessBody never stops answering, and counts what it was asked for.
type endlessBody struct{ read int64 }

func (b *endlessBody) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}

	b.read += int64(len(p))

	return len(p), nil
}

func (*endlessBody) Close() error { return nil }

// forwardingDoer hides the client behind a type an exchange knows nothing about.
type forwardingDoer struct{ doer Doer }

func (d forwardingDoer) Do(req *http.Request) (*http.Response, error) { return d.doer.Do(req) }

func TestExchange_MaxResponseBody(T *testing.T) {
	T.Parallel()

	endless := func(t *testing.T, opts ...Option) (*http.Client, *endlessBody) {
		t.Helper()

		body := &endlessBody{}
		resp := response(http.StatusOK, "")
		resp.Body = body

		return newClient(t, append(opts, WithTransport(&recordingTransport{resp: resp}))...), body
	}

	refused := func(t *testing.T, doer Doer, body *endlessBody, limit int64, opts ...ExchangeOption) {
		t.Helper()

		out, err := Exchange[claim](t.Context(), doer, http.MethodGet, "https://example.com/thing?token=secret", nil, opts...)
		test.EqOp(t, claim{}, out)

		tooLarge, ok := errors.AsType[*ResponseTooLargeError](err)
		must.True(t, ok, must.Sprintf("got %v", err))
		test.EqOp(t, ResponseTooLargeError{Method: http.MethodGet, Path: "/thing", Limit: limit}, *tooLarge)
		test.StrNotContains(t, err.Error(), "secret")
		test.LessEq(t, limit+1, body.read)
	}

	T.Run("the exchange's limit", func(t *testing.T) {
		t.Parallel()

		client, body := endless(t)
		refused(t, client, body, 100, WithMaxResponseBody(100))
	})

	T.Run("the package default", func(t *testing.T) {
		t.Parallel()

		client, body := endless(t)
		refused(t, client, body, DefaultMaxResponseBody)
	})

	T.Run("the client's limit", func(t *testing.T) {
		t.Parallel()

		client, body := endless(t, WithDefaultMaxResponseBody(200))
		refused(t, client, body, 200)
	})

	T.Run("the client's limit through other Doers", func(t *testing.T) {
		t.Parallel()

		client, body := endless(t, WithDefaultMaxResponseBody(200))

		bound, err := NewBaseURLClient(forwardingDoer{doer: client}, "https://example.com")
		must.NoError(t, err)

		refused(t, bound, body, 200)
	})

	T.Run("the exchange overrides the client", func(t *testing.T) {
		t.Parallel()

		client, body := endless(t, WithDefaultMaxResponseBody(200))
		refused(t, client, body, 300, WithMaxResponseBody(300))
	})

	T.Run("non-positive limits are ignored", func(t *testing.T) {
		t.Parallel()

		client, body := endless(t, WithDefaultMaxResponseBody(200), WithDefaultMaxResponseBody(0))
		refused(t, client, body, 200, WithMaxResponseBody(0), WithMaxResponseBody(-1))
	})

	for name, limit := range map[string]int64{
		"a body that exactly fills the limit is decoded": int64(len(`{"id":"abc","count":3}`)),
		"the largest limit does not overflow":            math.MaxInt64,
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			client := exchangeClient(t, &recordingTransport{resp: response(http.StatusOK, `{"id":"abc","count":3}`)})

			out, err := Exchange[claim](t.Context(), client, http.MethodGet, cacheURL, nil, WithMaxResponseBody(limit))
			must.NoError(t, err)
			test.EqOp(t, "abc", out.ID)
		})
	}

	// A download is the caller's to read, however long.
	T.Run("the client's limit leaves a plain request alone", func(t *testing.T) {
		t.Parallel()

		client, _ := endless(t, WithDefaultMaxResponseBody(10))

		resp, err := get(t.Context(), client, cacheURL)
		must.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })

		read, err := io.CopyN(io.Discard, resp.Body, 1000)
		must.NoError(t, err)
		test.EqOp(t, int64(1000), read)
	})
}
