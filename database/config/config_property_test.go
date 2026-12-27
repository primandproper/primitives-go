package databasecfg_test

import (
	"math"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/config"
	databasecfg "github.com/primandproper/primitives-go/v3/database/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// credentials generates any non-empty string, bytes that are not UTF-8 included,
// weighted toward the characters a URL gives a meaning to.
func credentials() *rapid.Generator[string] {
	return rapid.OneOf(
		rapid.StringN(1, -1, -1),
		rapid.StringOfN(rapid.SampledFrom([]rune(":/?#[]@!$&'()*+,;=% \\\"<>.\x00\né")), 1, 16, -1),
		rapid.Map(rapid.SliceOfN(rapid.Byte(), 1, 16), func(b []byte) string { return string(b) }),
	)
}

// hosts generates every kind of host a connection can name: a DNS name, an
// internationalized one, an address of either family with or without a zone, and
// a Unix socket directory. It leaves out a name holding a colon that is not an
// IPv6 address, which is not a host: a URL reads the colon as a port's.
func hosts() *rapid.Generator[string] {
	v6 := rapid.Map(rapid.SliceOfN(rapid.Byte(), 16, 16), func(b []byte) string {
		return netip.AddrFrom16([16]byte(b)).String()
	})

	return rapid.OneOf(
		rapid.StringMatching(`[a-zA-Z0-9_]([a-zA-Z0-9-]{0,10}[a-zA-Z0-9])?(\.[a-zA-Z0-9]{1,10}){0,3}`),
		rapid.StringMatching(`[a-zé-ÿα-ω]{1,10}\.example`),
		rapid.Map(rapid.SliceOfN(rapid.Byte(), 4, 4), func(b []byte) string { return netip.AddrFrom4([4]byte(b)).String() }),
		v6,
		rapid.Custom(func(t *rapid.T) string {
			return v6.Draw(t, "address") + "%" + rapid.StringMatching(`[a-z0-9._-]{1,10}`).Draw(t, "zone")
		}),
		rapid.Map(rapid.StringMatching(`[a-zA-Z0-9 /%@:?#._+-]{0,20}`), func(s string) string { return "/" + s }),
	)
}

func connectionDetails() *rapid.Generator[databasecfg.ConnectionDetails] {
	return rapid.Custom(func(t *rapid.T) databasecfg.ConnectionDetails {
		return databasecfg.ConnectionDetails{
			Username: credentials().Draw(t, "username"),
			Password: config.Secret(credentials().Draw(t, "password")),
			Database: credentials().Draw(t, "database"),
			Host:     hosts().Draw(t, "host"),
			Port:     rapid.Uint16Min(1).Draw(t, "port"),
			SSLMode: rapid.SampledFrom([]string{
				"",
				databasecfg.SSLModeDisable,
				databasecfg.SSLModePrefer,
				databasecfg.SSLModeRequire,
				databasecfg.SSLModeVerifyCA,
				databasecfg.SSLModeVerifyFull,
			}).Draw(t, "sslMode"),
			SSLRootCert: rapid.OneOf(rapid.Just(""), credentials()).Draw(t, "sslRootCert"),
		}
	})
}

// TestProperty_ConnectionDetails_URIRoundTrip compares against the details with
// their defaults applied, because URI writes an unset SSLMode as the mode it
// means.
func TestProperty_ConnectionDetails_URIRoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		original := connectionDetails().Draw(t, "details")
		must.NoError(t, original.ValidateWithContext(t.Context()))

		// Loading replaces what was there, so the destination starts out full.
		loaded := connectionDetails().Draw(t, "previous")
		must.NoError(t, loaded.LoadFromURL(original.URI()))

		// Password is compared on its own: a Secret prints as a redaction, so a
		// difference in one would be reported as two identical structs.
		test.EqOp(t, original.Password.Reveal(), loaded.Password.Reveal())
		test.EqOp(t, original.WithDefaults(), loaded)
	})
}

func TestProperty_ConnectionDetails_InvalidPortIsAnError(T *testing.T) {
	T.Parallel()

	ports := rapid.OneOf(
		rapid.Map(rapid.Uint64Min(math.MaxUint16+1), func(p uint64) string { return strconv.FormatUint(p, 10) }),
		rapid.StringMatching(`[1-9][0-9]{20,40}`),
		rapid.Map(rapid.Int64Max(-1), func(p int64) string { return strconv.FormatInt(p, 10) }),
		// Not a number. A character that ends the authority would leave a URL with
		// a different, possibly valid, port.
		rapid.StringMatching(`[0-9]{0,4}[a-zA-Z+. _,-][0-9a-zA-Z]{0,4}`),
	)

	rapid.Check(T, func(t *rapid.T) {
		original := connectionDetails().Draw(t, "details")
		port := ports.Draw(t, "port")

		// The port is the last ":<port>" before the path, and the path is the
		// first slash after the scheme, everything before it being escaped.
		scheme, rest, _ := strings.Cut(original.URI(), "://")
		authority, path, _ := strings.Cut(rest, "/")
		uri := scheme + "://" + authority[:strings.LastIndexByte(authority, ':')+1] + port + "/" + path

		loaded := original
		test.Error(t, loaded.LoadFromURL(uri), test.Sprintf("loaded port %d from %q", loaded.Port, port))
		test.EqOp(t, original, loaded, test.Sprint("a URL that was refused changed the details"))
	})
}
