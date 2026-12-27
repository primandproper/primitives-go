package oauth2server

import (
	"slices"
	"testing"

	"github.com/shoenig/test"
	"pgregory.net/rapid"
)

// redirectURIParts is a redirect URI whose port can be compared apart from the
// rest of it.
type redirectURIParts struct {
	origin, port, tail string
}

func (p redirectURIParts) String() string { return p.origin + p.port + p.tail }

// redirectURIs generates redirect URIs with a valid port or none. Everything is
// drawn from few enough values that two URIs often differ in one part only.
//
// A port that is not one, such as ":" or ":65536", is left out: RFC 8252 lets
// the port vary, and those are not ports.
func redirectURIs() *rapid.Generator[redirectURIParts] {
	return rapid.Custom(func(t *rapid.T) redirectURIParts {
		return redirectURIParts{
			origin: rapid.SampledFrom([]string{
				"http://127.0.0.1",
				"http://[::1]",
				// None of these is an http URI on a loopback IP literal.
				"https://127.0.0.1",
				"https://[::1]",
				"http://localhost",
				"http://127.0.0.1.attacker.example",
				"http://127.0.0.1@attacker.example",
				"http://127.0.0.1:1@attacker.example",
				"http://user@127.0.0.1",
				"http://127.0.0.2",
				"https://client.example",
				"com.example.app://127.0.0.1",
			}).Draw(t, "origin"),
			port: rapid.SampledFrom([]string{"", ":1", ":80", ":49152", ":65535"}).Draw(t, "port"),
			tail: rapid.SampledFrom([]string{"", "/cb", "/CB", "/%63b", "/cb/", "/cb?a=1", "/x:80"}).Draw(t, "tail"),
		}
	})
}

func TestProperty_RedirectURIRegistered_OnlyALoopbackPortVaries(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		registered := rapid.SliceOfN(redirectURIs(), 0, 3).Draw(t, "registered")

		raw := make([]string, 0, len(registered))
		for _, uri := range registered {
			raw = append(raw, uri.String())
		}

		// Several requests to a check, because the interesting ones differ from
		// a registered URI in one particular way.
		for range 10 {
			requested := redirectURIs().Draw(t, "requested")

			// Usually a registered URI with only one part changed.
			if len(registered) > 0 {
				relative := rapid.SampledFrom(registered).Draw(t, "relative")

				switch rapid.SampledFrom([]string{"origin", "port", "tail", "everything"}).Draw(t, "changed") {
				case "origin":
					requested.port, requested.tail = relative.port, relative.tail
				case "port":
					requested.origin, requested.tail = relative.origin, relative.tail
				case "tail":
					requested.origin, requested.port = relative.origin, relative.port
				}
			}

			portVaries := requested.origin == "http://127.0.0.1" || requested.origin == "http://[::1]"

			want := slices.ContainsFunc(registered, func(uri redirectURIParts) bool {
				return uri.origin == requested.origin && uri.tail == requested.tail && (portVaries || uri.port == requested.port)
			})

			test.EqOp(t, want, redirectURIRegistered(raw, requested.String()), test.Sprintf("requested %q", requested))
		}
	})
}

func TestProperty_RedirectURIRegistered_ArbitraryInputMatchesOnlyItself(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		// Neither string is a loopback URI: one starts with a character no
		// origin does.
		uri := rapid.Map(rapid.String(), func(s string) string { return "x" + s })
		registered := rapid.SliceOfN(uri, 1, 3).Draw(t, "registered")
		requested := uri.Draw(t, "requested")

		var want bool
		for _, r := range registered {
			want = want || r == requested
		}

		test.EqOp(t, want, redirectURIRegistered(registered, requested))
		test.True(t, redirectURIRegistered(registered, registered[len(registered)-1]))
	})
}
