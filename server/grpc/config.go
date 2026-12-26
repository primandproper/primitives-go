package grpc

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
// It never modifies cfg.
//
// Port is left alone, because zero is a setting: it asks the OS for an
// ephemeral port.
func (cfg Config) WithDefaults() Config {
	if cfg.MaxReceiveMessageSize == 0 {
		cfg.MaxReceiveMessageSize = DefaultMaxMessageSize
	}

	if cfg.MaxSendMessageSize == 0 {
		cfg.MaxSendMessageSize = DefaultMaxMessageSize
	}

	if cfg.ShutdownTimeout == 0 {
		cfg.ShutdownTimeout = config.Duration(DefaultShutdownTimeout)
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied.
//
// Port is not Required, because zero is meaningful: it asks the OS for an
// ephemeral port, the same reading server/http gives it.
//
// The TLS pair is checked together because NewGRPCServer enables TLS only when
// both files are named. Supplying one of them looks like TLS was configured and
// serves plaintext, which is the failure worth refusing at startup.
//
// Neither message size is Required, because zero is meaningful for both: it
// takes DefaultMaxMessageSize. What is rejected is a bound gRPC cannot express
// — a negative one, or one past UnboundedMessageSize — since the wire's length
// prefix is what sets that ceiling and no larger number can mean anything.
//
// AllowTLS12 and RequirePostQuantumKeyExchange are refused together: the hybrid
// key exchanges are TLS 1.3 only, so no TLS 1.2 client could ever connect.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	bothOrNeither := func(other string) validation.Rule {
		return validation.When(other != "", validation.Required)
	}

	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.TLSCertificateFile, bothOrNeither(resolved.TLSCertificateKeyFile)),
		validation.Field(&resolved.TLSCertificateKeyFile, bothOrNeither(resolved.TLSCertificateFile)),
		validation.Field(&resolved.AllowTLS12, validation.When(resolved.RequirePostQuantumKeyExchange,
			validation.Empty.Error("cannot be combined with requirePostQuantumKeyExchange, whose key exchanges are TLS 1.3 only"))),
		validation.Field(&resolved.MaxReceiveMessageSize, validation.Min(0), validation.Max(UnboundedMessageSize)),
		validation.Field(&resolved.MaxSendMessageSize, validation.Min(0), validation.Max(UnboundedMessageSize)),
		validation.Field(&resolved.ShutdownTimeout, validation.Min(time.Duration(0))),
	)
}
