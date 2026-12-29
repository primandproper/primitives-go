package webauthn

import (
	"strconv"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("supplies a ceremony timeout", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}.WithDefaults()

		test.EqOp(t, DefaultCeremonyTimeout, cfg.CeremonyTimeout.Duration())
	})

	T.Run("leaves a configured timeout alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{CeremonyTimeout: config.Duration(30 * time.Second)}.WithDefaults()

		test.EqOp(t, 30*time.Second, cfg.CeremonyTimeout.Duration())
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{RPID: "example.com"}
		_ = cfg.WithDefaults()

		test.Eq(t, Config{RPID: "example.com"}, cfg)
	})
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	valid := func() *Config {
		return &Config{
			RPID:          "example.com",
			RPDisplayName: "Example",
			RPOrigins:     []string{"https://example.com"},
		}
	}

	T.Run("accepts the three fields a ceremony needs", func(t *testing.T) {
		t.Parallel()

		must.NoError(t, valid().ValidateWithContext(t.Context()))
	})

	T.Run("accepts every user verification policy, and none", func(t *testing.T) {
		t.Parallel()

		for _, uv := range []string{
			"", UserVerificationRequired, UserVerificationPreferred, UserVerificationDiscouraged,
		} {
			cfg := valid()
			cfg.UserVerification = uv

			test.NoError(t, cfg.ValidateWithContext(t.Context()), test.Sprintf("policy %q", uv))
		}
	})

	// Every one of these is a service that starts and then cannot register a
	// passkey, which is a failure a user finds rather than a deployment.
	T.Run("rejects what the library would refuse at the first ceremony", func(t *testing.T) {
		t.Parallel()

		for name, mutate := range map[string]func(*Config){
			"no relying party id": func(cfg *Config) { cfg.RPID = "" },
			"no display name":     func(cfg *Config) { cfg.RPDisplayName = "" },
			"no origins":          func(cfg *Config) { cfg.RPOrigins = nil },
			// An origin is not an identifier: the identifier is the effective
			// domain, with no scheme and no port.
			"a relying party id with a scheme": func(cfg *Config) { cfg.RPID = "https://example.com" },
			"an unknown verification policy":   func(cfg *Config) { cfg.UserVerification = "sometimes" },
			"a negative ceremony timeout":      func(cfg *Config) { cfg.CeremonyTimeout = config.Duration(-time.Second) },
		} {
			cfg := valid()
			mutate(cfg)

			test.Error(t, cfg.ValidateWithContext(t.Context()), test.Sprintf("config %q", name))
		}
	})
}

func TestConfig_ValidateWithContext_origins(T *testing.T) {
	T.Parallel()

	withOrigins := func(origins ...string) *Config {
		return &Config{RPID: "example.com", RPDisplayName: "Example", RPOrigins: origins}
	}

	T.Run("accepts origins a client can report", func(t *testing.T) {
		t.Parallel()

		for _, origin := range []string{
			"https://example.com",
			"https://example.com/",
			"https://example.com:8443",
			"HTTPS://Example.com",
			"http://localhost",
			"http://localhost:3000",
			"http://LOCALHOST:3000",
			"http://127.0.0.1:3000",
			"http://127.1.2.3",
			"http://[::1]:3000",
			"android:apk-key-hash:7d1043473d55bfa90e8530d35801d4e381bc69f0",
			"android:apk-key-hash:pNiP5iKyQ8JwgGOaKA1zGPUPJIS-0H1xKCQcfIoGLck",
		} {
			test.NoError(t, withOrigins(origin).ValidateWithContext(t.Context()), test.Sprintf("origin %q", origin))
		}
	})

	T.Run("rejects the rest, naming the origin and the rule", func(t *testing.T) {
		t.Parallel()

		for origin, rule := range map[string]string{
			"":                             "must begin with https://",
			"example.com":                  "must begin with https://",
			"example.com:8443":             "must begin with https://",
			"ftp://example.com":            "must begin with https://",
			"ios:bundle-id:com.example":    "must begin with https://",
			"android:something-else:abc":   "must begin with https://",
			" https://example.com":         "whitespace",
			"https://example.com\n":        "whitespace",
			"https://exam ple.com":         "must be a URL",
			"https://example.com:port":     "must be a URL",
			"https://":                     "must have a host",
			"https:example.com":            "must have a host",
			"https://:8443":                "must have a host",
			"https://example.com:":         "empty port",
			"https://user:pw@example.com":  "userinfo",
			"https://example.com/app":      "must not have a path",
			"https://example.com//":        "must not have a path",
			"https://example.com?x=1":      "must not have a query",
			"https://example.com?":         "must not have a query",
			"https://example.com#top":      "must not have a fragment",
			"https://example.com#":         "must not have a fragment",
			"http://example.com":           "must use https",
			"http://localhost.example.com": "must use https",
			"http://192.168.1.10:3000":     "must use https",
		} {
			err := withOrigins(origin).ValidateWithContext(t.Context())
			must.Error(t, err, must.Sprintf("origin %q", origin))
			test.StrContains(t, err.Error(), strconv.Quote(origin))
			test.StrContains(t, err.Error(), rule)
		}
	})

	T.Run("checks every origin, not only the first", func(t *testing.T) {
		t.Parallel()

		err := withOrigins("https://example.com", "http://example.com").ValidateWithContext(t.Context())
		must.Error(t, err)
		test.StrContains(t, err.Error(), `"http://example.com"`)
	})
}

func TestConfig_protocolConfig(T *testing.T) {
	T.Parallel()

	T.Run("carries the configured relying party across", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			RPID:            "example.com",
			RPDisplayName:   "Example",
			RPOrigins:       []string{"https://example.com"},
			CeremonyTimeout: config.Duration(42 * time.Second),
		}

		protocolCfg := cfg.protocolConfig()

		test.EqOp(t, "example.com", protocolCfg.RPID)
		test.EqOp(t, "Example", protocolCfg.RPDisplayName)
		test.Eq(t, []string{"https://example.com"}, protocolCfg.RPOrigins)
	})

	// The one number in three places. Both ceremonies get the same bound, and
	// both get it whether or not user verification is discouraged — a ceremony
	// that takes longer because the authenticator asked for a PIN is not a
	// different ceremony.
	T.Run("gives both ceremonies the same enforced deadline", func(t *testing.T) {
		t.Parallel()

		protocolCfg := (&Config{CeremonyTimeout: config.Duration(42 * time.Second)}).protocolConfig()

		test.True(t, protocolCfg.Timeouts.Login.Enforce)
		test.True(t, protocolCfg.Timeouts.Registration.Enforce)
		test.EqOp(t, 42*time.Second, protocolCfg.Timeouts.Login.Timeout)
		test.EqOp(t, 42*time.Second, protocolCfg.Timeouts.Login.TimeoutUVD)
		test.EqOp(t, 42*time.Second, protocolCfg.Timeouts.Registration.Timeout)
		test.EqOp(t, 42*time.Second, protocolCfg.Timeouts.Registration.TimeoutUVD)
	})

	// Normalized, so that a trailing newline out of an environment file is not
	// a policy the library has never heard of — which it would answer by
	// verifying nothing.
	T.Run("normalizes the verification policy", func(t *testing.T) {
		t.Parallel()

		for _, spelling := range []string{"required", " Required ", "REQUIRED\n"} {
			protocolCfg := (&Config{UserVerification: spelling}).protocolConfig()

			test.EqOp(t, protocol.VerificationRequired,
				protocolCfg.AuthenticatorSelection.UserVerification, test.Sprintf("spelling %q", spelling))
		}
	})

	T.Run("leaves the policy unset when none is configured", func(t *testing.T) {
		t.Parallel()

		protocolCfg := (&Config{}).protocolConfig()

		// Unset rather than defaulted here: the protocol's own default is
		// preferred, and spelling it out would mean this package deciding what
		// the specification already decides.
		test.EqOp(t, protocol.UserVerificationRequirement(""),
			protocolCfg.AuthenticatorSelection.UserVerification)
	})
}
