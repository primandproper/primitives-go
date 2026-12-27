package oauth2server_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"

	"github.com/shoenig/test"
	"pgregory.net/rapid"
)

// allowedRedirectURI is ValidateRedirectURI's doc comment as a pattern: https to
// some host, http to a loopback host, or a scheme with a dot in it, and no
// fragment on any of them. It reads the string rather than a parsed URL, so it
// does not share a parser's opinion with the code it checks.
var allowedRedirectURI = regexp.MustCompile(`(?i)^(` +
	`https://([^/?#]*@)?([^/?#@:\[\]]+|\[[^/?#@\[\]]+\])(:[0-9]*)?([/?][^#]*)?` +
	`|http://([^/?#]*@)?(localhost|127\.0\.0\.1|\[::1\])(:[0-9]*)?([/?][^#]*)?` +
	`|[a-z][a-z0-9+-]*\.[a-z0-9+.-]*:[^#]*` +
	`)$`)

// nearlyRedirectURIs generates URIs that are allowed or one mistake away from it,
// so that the accepting branches are reached. An arbitrary string never is.
func nearlyRedirectURIs() *rapid.Generator[string] {
	return rapid.Custom(func(t *rapid.T) string {
		scheme := rapid.SampledFrom([]string{
			"https://", "https://", "https://", "http://", "http://", "http://", "HTTPS://", "https:", "https:/", "http:", "com.example.app:", "com.example.app://", "myapp:", "javascript:", "ftp://", "//", "",
		}).Draw(t, "scheme")
		user := rapid.SampledFrom([]string{"", "", "", "", "", "@", "user@", "user:pass@", "127.0.0.1@"}).Draw(t, "user")
		host := rapid.SampledFrom([]string{
			"", "client.example", "localhost", "127.0.0.1", "[::1]", "[::1", "::1", "127.0.0.1.attacker.example", "[2001:db8::1]", "é", "%", " ",
		}).Draw(t, "host")
		port := rapid.SampledFrom([]string{"", "", ":", ":80", ":x"}).Draw(t, "port")
		tail := rapid.SampledFrom([]string{
			"", "/", "/cb", "?a=1", "#", "#f", "/cb#", "/cb?a=1#", "/%23", "/%zz", "/\x00", "/é ", "@attacker.example", "\\@attacker.example",
			"/" + strings.Repeat("a", oauth2server.MaxRedirectURILength),
		}).Draw(t, "tail")

		return scheme + user + host + port + tail
	})
}

func TestProperty_ValidateRedirectURI_AcceptsOnlyWhatItDocuments(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		// Several to a check, because the ways to be nearly right are many.
		candidates := rapid.SliceOfN(rapid.OneOf(
			nearlyRedirectURIs(),
			nearlyRedirectURIs(),
			rapid.String(),
			rapid.Map(rapid.SliceOf(rapid.Byte()), func(b []byte) string { return string(b) }),
		), 10, 20).Draw(t, "candidates")

		for _, raw := range candidates {
			if err := oauth2server.ValidateRedirectURI(raw); err != nil {
				test.ErrorIs(t, err, oauth2server.ErrRegistrationRejected)

				continue
			}

			test.LessEq(t, oauth2server.MaxRedirectURILength, len(raw))
			test.RegexMatch(t, allowedRedirectURI, raw)
		}
	})
}

func TestProperty_ValidateRedirectURI_AcceptsTheThreeShapes(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		origin := rapid.OneOf(
			rapid.StringMatching(`https://[a-z0-9]{1,10}(\.[a-z]{2,5}){0,2}(:[1-9][0-9]{0,3})?`),
			rapid.StringMatching(`http://(127\.0\.0\.1|\[::1\]|localhost)(:[1-9][0-9]{0,3})?`),
			rapid.StringMatching(`[a-z]{1,5}(\.[a-z]{1,5}){1,2}:`),
		).Draw(t, "origin")
		tail := rapid.StringMatching(`(/([a-z.~_-]|%[0-9A-F]{2}){1,5}){0,3}(\?[a-z=&]{0,8})?`).Draw(t, "tail")

		test.NoError(t, oauth2server.ValidateRedirectURI(origin+tail))
	})
}
