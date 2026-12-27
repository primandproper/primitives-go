package kafka

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// The values SASLConfig.Mechanism accepts.
const (
	// SASLMechanismPlain sends the password to the broker as it is, so it needs
	// TLS to keep it private.
	SASLMechanismPlain = "PLAIN"
	// SASLMechanismSCRAMSHA256 proves knowledge of the password without sending it.
	SASLMechanismSCRAMSHA256 = "SCRAM-SHA-256"
	// SASLMechanismSCRAMSHA512 proves knowledge of the password without sending it.
	SASLMechanismSCRAMSHA512 = "SCRAM-SHA-512"
)

type (
	// Config configures a Kafka-backed message queue.
	Config struct {
		GroupID string   `env:"GROUP_ID" json:"groupId,omitempty" yaml:"groupId,omitempty"`
		Brokers []string `env:"BROKERS"  json:"brokers,omitempty" yaml:"brokers,omitempty"`
		// SASL authenticates to the brokers. Unset, no authentication is sent.
		SASL SASLConfig `envPrefix:"SASL_" json:"sasl,omitzero" yaml:"sasl,omitempty"`
		// TLS encrypts connections to the brokers. It is off by default.
		TLS config.ClientTLS `envPrefix:"TLS_" json:"tls,omitzero" yaml:"tls,omitempty"`
	}

	// SASLConfig is how to authenticate to the brokers. The zero value is no
	// authentication; anything else needs all three fields.
	SASLConfig struct {
		// Mechanism is one of the SASLMechanism constants.
		Mechanism string        `env:"MECHANISM" json:"mechanism,omitempty" yaml:"mechanism,omitempty"`
		Username  string        `env:"USERNAME"  json:"username,omitempty"  yaml:"username,omitempty"`
		Password  config.Secret `env:"PASSWORD"  json:"password,omitzero"   yaml:"password,omitempty"`
	}
)

var (
	_ validation.ValidatableWithContext = (*Config)(nil)
	_ validation.ValidatableWithContext = (*SASLConfig)(nil)
)

// ValidateWithContext validates a Config struct.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, cfg,
		validation.Field(&cfg.GroupID, validation.Required),
		validation.Field(&cfg.Brokers, validation.Required, validation.Length(1, 0)),
		validation.Field(&cfg.SASL, validation.By(func(any) error { return cfg.SASL.ValidateWithContext(ctx) })),
		validation.Field(&cfg.TLS, validation.By(func(any) error { return cfg.TLS.ValidateWithContext(ctx) })),
	)
}

// ValidateWithContext validates a SASLConfig struct.
func (cfg *SASLConfig) ValidateWithContext(context.Context) error {
	return cfg.check()
}

func (cfg *SASLConfig) check() error {
	if *cfg == (SASLConfig{}) {
		return nil
	}

	switch cfg.Mechanism {
	case SASLMechanismPlain, SASLMechanismSCRAMSHA256, SASLMechanismSCRAMSHA512:
	case "":
		return errors.New("SASL credentials are given without a mechanism")
	default:
		return errors.Newf("unknown SASL mechanism %q", cfg.Mechanism)
	}

	if cfg.Username == "" || cfg.Password == "" {
		return errors.Newf("SASL mechanism %s requires a username and a password", cfg.Mechanism)
	}

	return nil
}
