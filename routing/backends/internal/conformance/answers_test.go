package conformance

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/encoding"
	"github.com/primandproper/primitives-go/v3/routing"
	"github.com/primandproper/primitives-go/v3/routing/backends/chi"
	"github.com/primandproper/primitives-go/v3/routing/backends/gin"
	"github.com/primandproper/primitives-go/v3/routing/backends/httprouter"
	"github.com/primandproper/primitives-go/v3/routing/backends/stdlib"
	routingcfg "github.com/primandproper/primitives-go/v3/routing/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// answerRoutes are registered on every backend TestBackend_Answers asks. Each
// handler reports the route it is and the method it was given.
var answerRoutes = []struct{ method, pattern string }{
	{http.MethodGet, "/things/{slug}"},
	{http.MethodGet, "/things/{slug}/parts/{part}"},
	{http.MethodGet, "/slashed/"},
	{http.MethodPost, "/slashed"},
	{http.MethodGet, "/both"},
	{http.MethodHead, "/both"},
	{http.MethodGet, "/many/{id}"},
	{http.MethodPut, "/many/{key}"},
	{http.MethodDelete, "/many/{id}"},
	// A static route beside a parameter, under one method, with another method
	// that has neither.
	{http.MethodGet, "/mixed/fixed"},
	{http.MethodPost, "/other"},
	{http.MethodPost, "/write-only"},
	// Fixed text that has to be percent-escaped in a request, or may be.
	{http.MethodGet, "/café/{id}"},
	{http.MethodGet, "/a b"},
	{http.MethodGet, "/pre%20escaped"},
	{http.MethodGet, "/100%"},
	{http.MethodGet, "/jobs:run"},
	{http.MethodGet, "/"},
}

// answerCases are what every backend must answer. The first six are the table
// that the backends used to disagree on.
var answerCases = []struct {
	name   string
	method string
	target string
	// route is the pattern that must serve the request, or "" for none.
	route  string
	allow  string
	status int
}{
	{name: "HEAD on a GET route", method: http.MethodHead, target: "/things/x", status: http.StatusOK, route: "GET /things/{slug}"},
	{name: "wrong method", method: http.MethodPost, target: "/things/x", status: http.StatusMethodNotAllowed, allow: "GET, HEAD"},
	{name: "trailing slash", method: http.MethodGet, target: "/things/x/", status: http.StatusNotFound},
	{name: "doubled slash", method: http.MethodGet, target: "/things//x", status: http.StatusNotFound},
	{name: "wrong case", method: http.MethodGet, target: "/THINGS/x", status: http.StatusNotFound},
	{name: "OPTIONS outside CORS", method: http.MethodOptions, target: "/things/x", status: http.StatusMethodNotAllowed, allow: "GET, HEAD"},

	{name: "GET", method: http.MethodGet, target: "/things/x", status: http.StatusOK, route: "GET /things/{slug}"},
	{name: "HEAD on an escaped path", method: http.MethodHead, target: "/things/a%2Fb", status: http.StatusOK, route: "GET /things/{slug}"},
	{name: "wrong method on an escaped path", method: http.MethodPost, target: "/things/a%2Fb", status: http.StatusMethodNotAllowed, allow: "GET, HEAD"},
	{name: "an escaped slash does not reach a longer route", method: http.MethodGet, target: "/things/a%2Fparts/b", status: http.StatusNotFound},
	{name: "trailing slash on an escaped path", method: http.MethodGet, target: "/things/a%2Fb/", status: http.StatusNotFound},
	{name: "wrong method and a trailing slash", method: http.MethodPost, target: "/things/x/", status: http.StatusNotFound},
	{name: "HEAD and a trailing slash", method: http.MethodHead, target: "/things/x/", status: http.StatusNotFound},
	{name: "an empty parameter", method: http.MethodGet, target: "/things/", status: http.StatusNotFound},
	{name: "an empty parameter before a segment", method: http.MethodGet, target: "/things//parts/x", status: http.StatusNotFound},
	{name: "a dot segment", method: http.MethodGet, target: "/things/./x", status: http.StatusNotFound},
	{name: "a parent segment", method: http.MethodGet, target: "/other/../things/x", status: http.StatusNotFound},

	// A redirect built from this path would name another host.
	{name: "two leading slashes", method: http.MethodGet, target: "//evil.example/", status: http.StatusNotFound},
	{name: "two leading slashes on a real path", method: http.MethodGet, target: "//things/x", status: http.StatusNotFound},

	{name: "a route registered with a trailing slash", method: http.MethodGet, target: "/slashed/", status: http.StatusOK, route: "GET /slashed/"},
	{name: "that route without the slash", method: http.MethodGet, target: "/slashed", status: http.StatusMethodNotAllowed, allow: "POST"},
	{name: "that route is not a prefix", method: http.MethodGet, target: "/slashed/more", status: http.StatusNotFound},
	{name: "the root", method: http.MethodGet, target: "/", status: http.StatusOK, route: "GET /"},
	{name: "the root is not a prefix", method: http.MethodGet, target: "/nope", status: http.StatusNotFound},

	{name: "escaped fixed text", method: http.MethodGet, target: "/caf%C3%A9/x", status: http.StatusOK, route: "GET /café/{id}"},
	{name: "escaped fixed text in lower-case hex", method: http.MethodGet, target: "/caf%c3%a9/x", status: http.StatusOK, route: "GET /café/{id}"},
	{name: "escaped fixed text and an escaped slash", method: http.MethodGet, target: "/caf%C3%A9/a%2Fb", status: http.StatusOK, route: "GET /café/{id}"},
	{name: "HEAD on escaped fixed text", method: http.MethodHead, target: "/caf%C3%A9/a%2Fb", status: http.StatusOK, route: "GET /café/{id}"},
	{name: "wrong method on escaped fixed text", method: http.MethodPost, target: "/caf%C3%A9/a%2Fb", status: http.StatusMethodNotAllowed, allow: "GET, HEAD"},
	{name: "an escaped space in fixed text", method: http.MethodGet, target: "/a%20b", status: http.StatusOK, route: "GET /a b"},
	{name: "a plus is not a space in fixed text", method: http.MethodGet, target: "/a+b", status: http.StatusNotFound},
	{name: "a pattern registered escaped", method: http.MethodGet, target: "/pre%20escaped", status: http.StatusOK, route: "GET /pre%20escaped"},
	{name: "a percent sign in fixed text", method: http.MethodGet, target: "/100%25", status: http.StatusOK, route: "GET /100%"},
	{name: "needlessly escaped fixed text", method: http.MethodGet, target: "/th%69ngs/x", status: http.StatusOK, route: "GET /things/{slug}"},
	{name: "an escaped slash is not a separator in fixed text", method: http.MethodGet, target: "/things%2Fx", status: http.StatusNotFound},
	{name: "a colon in fixed text", method: http.MethodGet, target: "/jobs:run", status: http.StatusOK, route: "GET /jobs:run"},
	{name: "an escaped colon in fixed text", method: http.MethodGet, target: "/jobs%3Arun", status: http.StatusOK, route: "GET /jobs:run"},
	{name: "a colon in fixed text is not a parameter", method: http.MethodGet, target: "/jobsother", status: http.StatusNotFound},

	{name: "a HEAD route is preferred to the GET one", method: http.MethodHead, target: "/both", status: http.StatusOK, route: "HEAD /both"},
	{name: "HEAD on a route without GET", method: http.MethodHead, target: "/write-only", status: http.StatusMethodNotAllowed, allow: "POST"},
	{name: "Allow lists every method", method: http.MethodPost, target: "/many/1", status: http.StatusMethodNotAllowed, allow: "DELETE, GET, HEAD, PUT"},
	{name: "Allow lists only the path's methods", method: http.MethodDelete, target: "/mixed/fixed", status: http.StatusMethodNotAllowed, allow: "GET, HEAD"},
	{name: "an unknown method", method: "PROPFIND", target: "/things/x", status: http.StatusMethodNotAllowed, allow: "GET, HEAD"},
	{name: "an unknown method on an unknown path", method: "PROPFIND", target: "/nope", status: http.StatusNotFound},
	{name: "OPTIONS on an unknown path", method: http.MethodOptions, target: "/nope", status: http.StatusNotFound},
}

// TestBackend_Answers holds every backend to the answers routing.Backend
// documents for requests that no route matches, and for HEAD.
//
// The requests go through a real server, because it is net/http that drops the
// body of a HEAD response.
func TestBackend_Answers(T *testing.T) {
	T.Parallel()

	for _, impl := range implementations {
		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			b := impl.newBackend(t.Name())
			for _, r := range answerRoutes {
				b.Handle(r.method, r.pattern, http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
					res.Header().Set("X-Route", r.method+" "+r.pattern)
					res.Header().Set("X-Method", req.Method)
					_, _ = io.WriteString(res, "body")
				}))
			}

			server := httptest.NewServer(b.Handler())
			t.Cleanup(server.Close)

			client := server.Client()
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

			for _, tc := range answerCases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()

					req, err := http.NewRequestWithContext(t.Context(), tc.method, server.URL+tc.target, http.NoBody)
					must.NoError(t, err)

					// Present on a cross-origin request that is not a preflight.
					req.Header.Set("Origin", "https://example.com")

					res, err := client.Do(req)
					must.NoError(t, err)

					body, err := io.ReadAll(res.Body)
					must.NoError(t, err)
					must.NoError(t, res.Body.Close())

					test.EqOp(t, tc.status, res.StatusCode)
					test.EqOp(t, tc.route, res.Header.Get("X-Route"))
					test.EqOp(t, tc.allow, strings.Join(res.Header.Values("Allow"), "|"))
					test.EqOp(t, "", res.Header.Get("Location"))

					if tc.route != "" {
						test.EqOp(t, tc.method, res.Header.Get("X-Method"))
					}

					if tc.method == http.MethodHead {
						test.EqOp(t, "", string(body))
					}
				})
			}
		})
	}
}

// TestBackend_AnswersForARewrittenPath checks that the path answered for is the
// one middleware left behind, for every method.
func TestBackend_AnswersForARewrittenPath(T *testing.T) {
	T.Parallel()

	for _, impl := range implementations {
		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			b := impl.newBackend(t.Name())
			b.Use(func(next http.Handler) http.Handler { return http.StripPrefix("/v1", next) })
			b.Handle(http.MethodGet, "/x/{id}", http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
				res.Header().Set("X-Id", b.PathValue(req, "id"))
			}))

			for method, status := range map[string]int{
				http.MethodGet:  http.StatusOK,
				http.MethodHead: http.StatusOK,
				http.MethodPost: http.StatusMethodNotAllowed,
			} {
				rec := httptest.NewRecorder()
				b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, "/v1/x/a%2Fb", http.NoBody))

				test.EqOp(t, status, rec.Code, test.Sprint(method))

				if status == http.StatusOK {
					test.EqOp(t, "a/b", rec.Header().Get("X-Id"), test.Sprint(method))
				} else {
					test.EqOp(t, "GET, HEAD", rec.Header().Get("Allow"))
				}
			}
		})
	}
}

// TestBackend_EmptyRewrittenPath checks that a path middleware leaves empty is
// the root.
func TestBackend_EmptyRewrittenPath(T *testing.T) {
	T.Parallel()

	for _, impl := range implementations {
		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			b := impl.newBackend(t.Name())
			b.Use(func(next http.Handler) http.Handler { return http.StripPrefix("/v1", next) })
			b.Handle(http.MethodGet, "/", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

			for method, status := range map[string]int{
				http.MethodGet:  http.StatusOK,
				http.MethodHead: http.StatusOK,
				http.MethodPost: http.StatusMethodNotAllowed,
			} {
				rec := httptest.NewRecorder()
				b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, "/v1", http.NoBody))

				test.EqOp(t, status, rec.Code, test.Sprint(method))
			}
		})
	}
}

// TestBackend_TrailingSlashDoesNotHideAParameter covers a fixed route that
// differs from the request only by a trailing slash, beside a parameter that
// matches it. httprouter refuses such pairs, so it is left out. gin's tree stops
// at the fixed route.
func TestBackend_TrailingSlashDoesNotHideAParameter(T *testing.T) {
	T.Parallel()

	for _, impl := range implementations {
		if impl.name == "httprouter" {
			continue
		}

		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			b := impl.newBackend(t.Name())
			for _, pattern := range []string{
				"/users/{id}", "/users/me/",
				"/pairs/{a}/{b}", "/pairs/{a}/new/",
				"/slashed/{id}/", "/slashed/me/x/", "/slashed/men/",
			} {
				b.Handle(http.MethodGet, pattern, http.HandlerFunc(func(res http.ResponseWriter, _ *http.Request) {
					res.Header().Set("X-Route", pattern)
				}))
			}

			for target, route := range map[string]string{
				"/users/me":     "/users/{id}",
				"/users/me/":    "/users/me/",
				"/pairs/x/new":  "/pairs/{a}/{b}",
				"/pairs/x/new/": "/pairs/{a}/new/",
				"/slashed/me/":  "/slashed/{id}/",
				"/slashed/men/": "/slashed/men/",
				"/slashed/me":   "",
				"/users/you/":   "",
			} {
				for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
					status := http.StatusOK

					switch {
					case route == "":
						status = http.StatusNotFound
					case method == http.MethodPost:
						status = http.StatusMethodNotAllowed
					}

					rec := httptest.NewRecorder()
					b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, target, http.NoBody))

					test.EqOp(t, status, rec.Code, test.Sprintf("%s %s", method, target))

					if status == http.StatusOK {
						test.EqOp(t, route, rec.Header().Get("X-Route"), test.Sprintf("%s %s", method, target))
					}
				}
			}
		})
	}
}

// TestBackend_ShorterRouteDoesNotHideALongerOne covers a route that fits the
// start of the request but ends too soon, beside a longer one that starts with a
// parameter. httprouter refuses the pair.
func TestBackend_ShorterRouteDoesNotHideALongerOne(T *testing.T) {
	T.Parallel()

	for _, impl := range implementations {
		if impl.name == "httprouter" {
			continue
		}

		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			var got string

			b := impl.newBackend(t.Name())
			b.Handle(http.MethodGet, "/a/{second}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			b.Handle(http.MethodGet, "/{first}/b/c", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
				got = b.PathValue(req, "first")
			}))

			rec := httptest.NewRecorder()
			b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/a/b/c", http.NoBody))

			test.EqOp(t, http.StatusOK, rec.Code)
			test.EqOp(t, "a", got)
		})
	}
}

// TestBackend_AllowIsNotCarriedOver covers a static route beside a parameter,
// which only some of the libraries accept, so httprouter is left out. gin's own
// Allow header lists POST here, for a path that has no POST route.
func TestBackend_AllowIsNotCarriedOver(T *testing.T) {
	T.Parallel()

	for _, impl := range implementations {
		if impl.name == "httprouter" {
			continue
		}

		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			b := impl.newBackend(t.Name())
			handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
			b.Handle(http.MethodGet, "/a/{id}", handler)
			b.Handle(http.MethodGet, "/a/c", handler)
			b.Handle(http.MethodPost, "/z", handler)

			rec := httptest.NewRecorder()
			b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/a/c", http.NoBody))

			test.EqOp(t, http.StatusMethodNotAllowed, rec.Code)
			test.EqOp(t, "GET, HEAD", rec.Header().Get("Allow"))
		})
	}
}

// TestRouter_HeadOnGetRoute checks that a typed GET route binds its parameters
// for a HEAD request too.
func TestRouter_HeadOnGetRoute(T *testing.T) {
	T.Parallel()

	for _, impl := range implementations {
		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			r := routing.New(impl.newBackend(t.Name()), encoding.NewServerEncoderDecoder(encoding.ContentTypeJSON))

			var seen string

			routing.Get(r, "/things/{slug}", func(_ context.Context, in slugInput) (routing.Empty, error) {
				seen = in.Slug

				return routing.Empty{}, nil
			})
			must.NoError(t, r.Err())

			rec := httptest.NewRecorder()
			r.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/things/a%2Fb", http.NoBody))

			test.EqOp(t, http.StatusOK, rec.Code)
			test.EqOp(t, "a/b", seen)
		})
	}
}

// configured builds each backend from configuration, so the tests using it also
// cover the setting reaching the backend.
func configured(t *testing.T, provider string, edit func(*routingcfg.Config)) routing.Backend {
	t.Helper()

	cfg := &routingcfg.Config{
		Provider:   provider,
		Chi:        &chi.Config{ServiceName: t.Name()},
		Stdlib:     &stdlib.Config{ServiceName: t.Name()},
		HTTPRouter: &httprouter.Config{ServiceName: t.Name()},
		Gin:        &gin.Config{ServiceName: t.Name()},
	}
	if edit != nil {
		edit(cfg)
	}

	b, err := routingcfg.NewBackend(t.Context(), cfg)
	must.NoError(t, err)

	return b
}

func TestBackend_RequestTimeout(T *testing.T) {
	T.Parallel()

	const timeout = time.Millisecond

	for _, impl := range implementations {
		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			// waits serves until its context ends, or for long enough past the
			// timeout to show that it does not.
			waits := http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
				select {
				case <-req.Context().Done():
				case <-time.After(50 * timeout):
					res.WriteHeader(http.StatusNoContent)
				}
			})

			serve := func(b routing.Backend) int {
				rec := httptest.NewRecorder()
				b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/wait", http.NoBody))

				return rec.Code
			}

			short := func(cfg *routingcfg.Config) { cfg.RequestTimeout = new(config.Duration(timeout)) }

			timed := configured(t, impl.name, short)
			timed.Handle(http.MethodGet, "/wait", waits)
			test.EqOp(t, http.StatusGatewayTimeout, serve(timed))

			optedOut := configured(t, impl.name, short)
			optedOut.Handle(http.MethodGet, "/wait", routing.RequestTimeout(0)(waits))
			test.EqOp(t, http.StatusNoContent, serve(optedOut))

			for name, expected := range map[string]time.Duration{"default": routing.DefaultRequestTimeout, "none": 0} {
				b := configured(t, impl.name, func(cfg *routingcfg.Config) {
					if name == "none" {
						cfg.RequestTimeout = new(config.Duration(0))
					}
				})

				b.Handle(http.MethodGet, "/wait", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
					deadline, ok := req.Context().Deadline()
					test.EqOp(t, expected > 0, ok, test.Sprint(name))

					if ok {
						test.LessEq(t, expected, time.Until(deadline))
						test.Greater(t, expected-time.Minute, time.Until(deadline))
					}
				}))
				serve(b)
			}
		})
	}
}

func TestBackend_RequestID(T *testing.T) {
	T.Parallel()

	requestIDFuncs := map[string]func(*http.Request) string{
		"chi":        chi.RequestIDFunc,
		"stdlib":     stdlib.RequestIDFunc,
		"httprouter": httprouter.RequestIDFunc,
		"gin":        gin.RequestIDFunc,
	}

	for _, impl := range implementations {
		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			var got string

			b := impl.newBackend(t.Name())
			b.Handle(http.MethodGet, "/", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
				got = requestIDFuncs[impl.name](req)
			}))

			for sent, kept := range map[string]bool{
				"abc-123":                true,
				strings.Repeat("a", 300): false,
				"abc\x07":                false,
			} {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
				req.Header.Set("X-Request-Id", sent)
				b.Handler().ServeHTTP(httptest.NewRecorder(), req)

				test.NotEqOp(t, "", got)
				test.EqOp(t, kept, got == sent, test.Sprintf("sent %q, got %q", sent, got))
			}
		})
	}
}

func TestBackend_SecurityHeaders(T *testing.T) {
	T.Parallel()

	names := []string{"X-Content-Type-Options", "X-Frame-Options", "Strict-Transport-Security"}

	for _, impl := range implementations {
		T.Run(impl.name, func(t *testing.T) {
			t.Parallel()

			// A 404, because it is the response no handler gets to set them on.
			headers := func(b routing.Backend) []string {
				b.Handle(http.MethodGet, "/", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

				rec := httptest.NewRecorder()
				b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "//nope", http.NoBody))
				must.EqOp(t, http.StatusNotFound, rec.Code)

				values := make([]string, 0, len(names))
				for _, name := range names {
					values = append(values, rec.Header().Get(name))
				}

				return values
			}

			off := headers(configured(t, impl.name, nil))
			// http.NotFound sends nosniff itself.
			test.Eq(t, []string{"", ""}, off[1:])

			on := headers(configured(t, impl.name, func(cfg *routingcfg.Config) { cfg.SecurityHeaders.Enabled = true }))
			test.Eq(t, []string{"nosniff", "DENY", "max-age=31536000"}, on)
		})
	}
}
