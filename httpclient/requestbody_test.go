package httpclient

import (
	"context"
	"net/http"
	"strings"
	"testing"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// refusingPolicy is a retry.Policy that never runs the operation, the way a real
// one answers a context that is already done.
type refusingPolicy struct{ err error }

func (p *refusingPolicy) Execute(context.Context, func(context.Context) error) error { return p.err }

// http.Client leaves the body to the transport, so one that refuses a request
// and does not close it leaks whatever pipe or file was behind it.
func TestRefusedRequestBodyIsClosed(T *testing.T) {
	T.Parallel()

	boom := platformerrors.New("refused")

	for name, opt := range map[string]Option{
		"rate limited": WithRateLimit(&stubLimiter{allow: func(string) (bool, error) { return false, nil }}),
		"rate limiter unavailable": WithRateLimit(&stubLimiter{
			allow: func(string) (bool, error) { return false, boom },
		}),
		"open circuit":                WithCircuitBreaker(openBreaker()),
		"retry policy never attempts": WithRetryPolicy(&refusingPolicy{err: boom}),
		"policy silent about it":      WithRetryPolicy(&refusingPolicy{}),
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			client := newClient(t, opt, WithTransport(roundTripperFunc(func(*http.Request) (*http.Response, error) {
				t.Error("the request reached the wire")

				return nil, boom
			})))

			body := &trackedBody{Reader: strings.NewReader("body")}

			// A PUT that can be rewound, so the retry transport takes it into its
			// loop rather than passing it straight through.
			req := newRequest(t.Context(), http.MethodPut, "http://example.com/thing", strings.NewReader("body"))
			req.Body = body

			resp, err := client.Do(req)
			must.Error(t, err)
			must.Nil(t, resp)
			test.True(t, body.closed)
		})
	}
}
