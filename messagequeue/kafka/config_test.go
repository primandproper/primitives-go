package kafka

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Brokers: []string{"localhost:9092"},
			GroupID: "test-group",
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with empty brokers", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Brokers: []string{},
			GroupID: "test-group",
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with nil brokers", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			GroupID: "test-group",
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with empty group id", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Brokers: []string{"localhost:9092"},
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})
}

func TestConfig_ValidateWithContext_Security(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		sasl     SASLConfig
		complain string
		tls      config.ClientTLS
	}{
		"TLS":                    {tls: config.ClientTLS{Enabled: true}},
		"PLAIN":                  {sasl: SASLConfig{Mechanism: SASLMechanismPlain, Username: "u", Password: "p"}},
		"SCRAM-SHA-256":          {sasl: SASLConfig{Mechanism: SASLMechanismSCRAMSHA256, Username: "u", Password: "p"}},
		"SCRAM-SHA-512":          {sasl: SASLConfig{Mechanism: SASLMechanismSCRAMSHA512, Username: "u", Password: "p"}},
		"TLS settings, TLS off":  {tls: config.ClientTLS{CAFile: "ca.pem"}, complain: "not enabled"},
		"unknown mechanism":      {sasl: SASLConfig{Mechanism: "GSSAPI", Username: "u", Password: "p"}, complain: "GSSAPI"},
		"no mechanism":           {sasl: SASLConfig{Username: "u", Password: "p"}, complain: "without a mechanism"},
		"mechanism, no username": {sasl: SASLConfig{Mechanism: SASLMechanismPlain, Password: "p"}, complain: "requires a username"},
		"mechanism, no password": {sasl: SASLConfig{Mechanism: SASLMechanismPlain, Username: "u"}, complain: "requires a username"},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := &Config{Brokers: []string{"localhost:9092"}, GroupID: "test-group", SASL: tc.sasl, TLS: tc.tls}

			err := cfg.ValidateWithContext(t.Context())
			if tc.complain == "" {
				test.NoError(t, err)
			} else {
				test.ErrorContains(t, err, tc.complain)
			}
		})
	}
}
