package oauth2server

import (
	"strconv"
	"strings"
)

// redirectURIRegistered reports whether an authorization request may name
// requested, given the URIs its client registered.
//
// Exact, byte for byte. Not a prefix, not "same host", not "ignoring the query
// string" — every one of those has been somebody's takeover.
//
// The one exception is the port of an http URI on a loopback IP literal. RFC
// 8252 §7.3: "The authorization server MUST allow any port to be specified at
// the time of the request for loopback IP redirect URIs", because a native
// client listens on whatever ephemeral port the operating system gives it.
// OAuth 2.1 keeps it as the only departure from exact matching. "localhost"
// does not get it: §7.3 covers IP literals, and §8.3 recommends against the
// name.
func redirectURIRegistered(registered []string, requested string) bool {
	requestedPortless, requestedLoopback := cutLoopbackPort(requested)

	for _, uri := range registered {
		if uri == requested {
			return true
		}

		if !requestedLoopback {
			continue
		}

		if portless, ok := cutLoopbackPort(uri); ok && portless == requestedPortless {
			return true
		}
	}

	return false
}

// cutLoopbackPort returns raw without its port, and whether raw is an http URI
// on a loopback IP literal at all.
//
// It cuts the string rather than parsing and re-rendering it, so that everything
// but the port is still compared byte for byte: two spellings a parser would
// normalize into one stay different.
func cutLoopbackPort(raw string) (portless string, ok bool) {
	for _, origin := range []string{schemeHTTP + "://127.0.0.1", schemeHTTP + "://[::1]"} {
		rest, found := strings.CutPrefix(raw, origin)
		if !found {
			continue
		}

		// The authority runs to the first of these. What is left of it after
		// the host has to be a port and nothing else, which is what refuses
		// "127.0.0.1.attacker.example" and "127.0.0.1:1@attacker.example".
		end := strings.IndexAny(rest, "/?#")
		if end < 0 {
			end = len(rest)
		}

		if authority := rest[:end]; authority != "" {
			port, hasPort := strings.CutPrefix(authority, ":")
			if !hasPort {
				return "", false
			}

			if _, err := strconv.ParseUint(port, 10, 16); err != nil {
				return "", false
			}
		}

		return origin + rest[end:], true
	}

	return "", false
}
