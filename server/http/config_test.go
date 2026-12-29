package http

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_Validate(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			StartupDeadline: config.Duration(time.Second),
			Port:            8080,
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	// Port 0 asks the OS for an ephemeral port, which is a real configuration
	// and the one the tests in this package bind on.
	T.Run("accepts an unset port", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			StartupDeadline: config.Duration(time.Second),
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	// A zero StartupDeadline means the bind is unbounded, which is the default.
	T.Run("accepts an unset startup deadline", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Port: 8080,
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("rejects a negative timeout", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Port:        8080,
			ReadTimeout: config.Duration(-time.Second),
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("returns error with partial apple app site association config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			StartupDeadline:         config.Duration(time.Second),
			Port:                    8080,
			AppleAppSiteAssociation: &AppleAppSiteAssociationConfig{TeamID: "ABCD1234XY"},
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("accepts the zero config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})
}

func TestConfig_ValidateWithContext_certificatePair(T *testing.T) {
	T.Parallel()

	T.Run("accepts a complete pair", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{SSLCertificateFile: "cert.pem", SSLCertificateKeyFile: "key.pem"}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	// Half a pair reads as "TLS is configured" and would serve plaintext. The
	// colon keeps sslCertificate from matching sslCertificateKey.
	T.Run("refuses a certificate with no key", func(t *testing.T) {
		t.Parallel()

		err := (&Config{SSLCertificateFile: "cert.pem"}).ValidateWithContext(t.Context())

		must.Error(t, err)
		test.StrContains(t, err.Error(), "sslCertificateKey:")
		test.StrNotContains(t, err.Error(), "sslCertificate:")
	})

	T.Run("refuses a key with no certificate", func(t *testing.T) {
		t.Parallel()

		err := (&Config{SSLCertificateKeyFile: "key.pem"}).ValidateWithContext(t.Context())

		must.Error(t, err)
		test.StrContains(t, err.Error(), "sslCertificate:")
		test.StrNotContains(t, err.Error(), "sslCertificateKey:")
	})
}

func TestConfig_ShutdownTimeout(T *testing.T) {
	T.Parallel()

	T.Run("defaults when unset", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, DefaultShutdownTimeout, Config{}.WithDefaults().ShutdownTimeout.Duration())
	})

	T.Run("keeps a configured value", func(t *testing.T) {
		t.Parallel()

		cfg := Config{ShutdownTimeout: config.Duration(time.Second)}

		test.EqOp(t, time.Second, cfg.WithDefaults().ShutdownTimeout.Duration())
	})

	T.Run("rejects a negative value", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{ShutdownTimeout: config.Duration(-time.Second)}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})
}

func TestConfig_ValidateWithContext_tlsPolicy(T *testing.T) {
	T.Parallel()

	T.Run("accepts either choice alone", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, (&Config{AllowTLS12: true}).ValidateWithContext(t.Context()))
		test.NoError(t, (&Config{RequirePostQuantumKeyExchange: true}).ValidateWithContext(t.Context()))
	})

	T.Run("refuses both together", func(t *testing.T) {
		t.Parallel()

		err := (&Config{AllowTLS12: true, RequirePostQuantumKeyExchange: true}).ValidateWithContext(t.Context())

		must.Error(t, err)
		test.StrContains(t, err.Error(), "allowTLS12")
		test.StrContains(t, err.Error(), "requirePostQuantumKeyExchange")
	})
}
