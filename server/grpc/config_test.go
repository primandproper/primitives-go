package grpc

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("accepts a plaintext server", func(t *testing.T) {
		t.Parallel()

		must.NoError(t, (&Config{}).ValidateWithContext(t.Context()))
	})

	T.Run("accepts a complete TLS pair", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{TLSCertificateFile: "cert.pem", TLSCertificateKeyFile: "key.pem"}

		must.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("refuses a certificate with no key", func(t *testing.T) {
		t.Parallel()

		// Half a pair reads as "TLS is configured" and serves plaintext.
		cfg := &Config{TLSCertificateFile: "cert.pem"}

		err := cfg.ValidateWithContext(t.Context())
		must.Error(t, err)
		test.StrContains(t, err.Error(), "tlsCertificateKey")
	})

	T.Run("refuses a key with no certificate", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{TLSCertificateKeyFile: "key.pem"}

		err := cfg.ValidateWithContext(t.Context())
		must.Error(t, err)
		test.StrContains(t, err.Error(), "tlsCertificate")
	})
}

func TestConfig_ValidateWithContext_messageSizes(T *testing.T) {
	T.Parallel()

	T.Run("accepts zero, which takes the default", func(t *testing.T) {
		t.Parallel()

		must.NoError(t, (&Config{MaxReceiveMessageSize: 0, MaxSendMessageSize: 0}).ValidateWithContext(t.Context()))
	})

	T.Run("accepts the largest bound gRPC can express", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{MaxReceiveMessageSize: UnboundedMessageSize, MaxSendMessageSize: UnboundedMessageSize}

		must.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("refuses a negative receive bound", func(t *testing.T) {
		t.Parallel()

		err := (&Config{MaxReceiveMessageSize: -1}).ValidateWithContext(t.Context())

		must.Error(t, err)
		test.StrContains(t, err.Error(), "maxReceiveMessageSize")
	})

	T.Run("refuses a negative send bound", func(t *testing.T) {
		t.Parallel()

		err := (&Config{MaxSendMessageSize: -1}).ValidateWithContext(t.Context())

		must.Error(t, err)
		test.StrContains(t, err.Error(), "maxSendMessageSize")
	})

	T.Run("refuses a bound past what the wire can carry", func(t *testing.T) {
		t.Parallel()

		// The length prefix is what sets the ceiling, so a larger number cannot
		// mean anything.
		err := (&Config{MaxSendMessageSize: UnboundedMessageSize + 1}).ValidateWithContext(t.Context())

		must.Error(t, err)
		test.StrContains(t, err.Error(), "maxSendMessageSize")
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
