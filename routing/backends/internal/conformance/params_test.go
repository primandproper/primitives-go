package conformance

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/encoding"
	"github.com/primandproper/primitives-go/v3/routing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// Paging is embedded by pointer, so its parameter sits behind a pointer that is
// nil until the body or the binder allocates it.
type Paging struct {
	Cursor string `query:"cursor"`
}

// paramsInput carries a parameter from every location next to a body field. None
// of the parameters has a json tag, which is what lets a decoder match one by its
// Go name.
type paramsInput struct {
	*Paging
	Slug    string   `path:"slug"`
	Role    string   `header:"X-Role"`
	Session string   `cookie:"sid"`
	Name    string   `json:"name"`
	Tags    []string `query:"tag"`
	IDs     []int    `query:"id"`
	Limit   int      `query:"limit"`
}

const bodyNamingEveryParam = `{"name":"n","Slug":"body","Role":"admin","Session":"body",` +
	`"Limit":999,"Tags":["body"],"IDs":[9],"Cursor":"body"}`

// serveParams posts body to a route taking a paramsInput, and returns the status
// and what the handler was given, or nil if it did not run.
func serveParams(t *testing.T, impl implementation, target, body string, prepare func(*http.Request)) (int, *paramsInput) {
	t.Helper()

	r := routing.New(impl.newBackend(t.Name()), encoding.NewServerEncoderDecoder(encoding.ContentTypeJSON))

	var seen *paramsInput

	routing.Post(r, "/things/{slug}", func(_ context.Context, in paramsInput) (routing.Empty, error) {
		seen = &in

		return routing.Empty{}, nil
	})
	must.NoError(t, r.Err())

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(body))
	req.Header.Set(encoding.ContentTypeHeaderKey, "application/json")

	if prepare != nil {
		prepare(req)
	}

	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, req)

	return rec.Code, seen
}

// TestRouter_BodyCannotSetParameters holds a parameter field to its parameter: a
// gateway that strips X-Role is not bypassed by a client naming Role in the body.
func TestRouter_BodyCannotSetParameters(T *testing.T) {
	T.Parallel()

	for _, impl := range implementations {
		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			t.Run("absent parameters are zero", func(t *testing.T) {
				t.Parallel()

				_, seen := serveParams(t, impl, "/things/s", bodyNamingEveryParam, nil)
				must.NotNil(t, seen)

				test.EqOp(t, "n", seen.Name)
				test.EqOp(t, "s", seen.Slug)
				test.EqOp(t, "", seen.Role)
				test.EqOp(t, "", seen.Session)
				test.EqOp(t, 0, seen.Limit)
				test.Nil(t, seen.Tags)
				test.Nil(t, seen.IDs)

				if seen.Paging != nil {
					test.EqOp(t, "", seen.Cursor)
				}
			})

			t.Run("empty parameters are zero", func(t *testing.T) {
				t.Parallel()

				_, seen := serveParams(t, impl, "/things/s?limit=&tag=", bodyNamingEveryParam, func(req *http.Request) {
					req.Header.Set("X-Role", "")
				})
				must.NotNil(t, seen)

				test.EqOp(t, "", seen.Role)
				test.EqOp(t, 0, seen.Limit)
				test.Nil(t, seen.Tags)
			})

			for name, body := range map[string]string{
				"parameters win over the body":         bodyNamingEveryParam,
				"parameters bind without a body field": `{"name":"n"}`,
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()

					_, seen := serveParams(t, impl, "/things/s?limit=5&tag=a&id=1&cursor=c", body, func(req *http.Request) {
						req.Header.Set("X-Role", "reader")
						req.AddCookie(&http.Cookie{Name: "sid", Value: "abc"})
					})
					must.NotNil(t, seen)

					test.EqOp(t, "n", seen.Name)
					test.EqOp(t, "s", seen.Slug)
					test.EqOp(t, "reader", seen.Role)
					test.EqOp(t, "abc", seen.Session)
					test.EqOp(t, 5, seen.Limit)
					test.Eq(t, []string{"a"}, seen.Tags)
					test.Eq(t, []int{1}, seen.IDs)
					must.NotNil(t, seen.Paging)
					test.EqOp(t, "c", seen.Cursor)
				})
			}
		})
	}
}

func TestRouter_RepeatedQueryParameters(T *testing.T) {
	T.Parallel()

	for _, impl := range implementations {
		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			t.Run("bind in order, skipping empty values", func(t *testing.T) {
				t.Parallel()

				_, seen := serveParams(t, impl, "/things/s?tag=b&id=2&tag=&tag=a&id=1", `{"name":"n"}`, nil)
				must.NotNil(t, seen)

				test.Eq(t, []string{"b", "a"}, seen.Tags)
				test.Eq(t, []int{2, 1}, seen.IDs)
			})

			t.Run("one bad value refuses the request", func(t *testing.T) {
				t.Parallel()

				code, seen := serveParams(t, impl, "/things/s?id=1&id=x", `{"name":"n"}`, nil)
				test.Nil(t, seen)
				test.EqOp(t, http.StatusBadRequest, code)
			})
		})
	}
}
