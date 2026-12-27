// Package retrycfg builds a retry.Policy from configuration — exponential
// backoff, which an unset provider selects, or noop, which has to be named.
//
// Its Config is embedded in the configs of the packages that retry (outbox,
// saga, metering, dataprivacy, jobs, webhooks) as well as read from the
// environment directly, which is why its zero value is meaningful: WithDefaults
// fills it in, and every constructor here validates the result, so a
// nonsensical multiplier is an error rather than a policy that shrinks its
// backoff.
//
// It also exports the schedule itself. DelayFor and ScheduledDelayFor exist for
// callers that cannot retry by sleeping — a worker persisting "try again at T"
// into a row has to survive the process — so the backoff a policy would have
// waited and the backoff a row is scheduled for are computed once rather than
// twice. They are not constructors and do not validate: a caller passing them a
// Config validates it where the Config is loaded.
package retrycfg

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	defaultMaxAttempts  = 3
	defaultInitialDelay = 100 * time.Millisecond
	defaultMaxDelay     = 5 * time.Second
	defaultMultiplier   = 2.0
	defaultJitter       = JitterEqual
)

// The jitter strategies Config.Jitter names.
const (
	// JitterEqual keeps half of each delay and spreads the other half; see
	// retry.Equal. It is what an unset Jitter selects.
	JitterEqual = "equal"
	// JitterFull spreads each delay across its whole interval; see retry.Full.
	JitterFull = "full"
	// JitterNone waits the exact schedule. Processes that fail together then
	// retry together, so turning jitter off has to be named.
	JitterNone = "none"
)

// Config configures retry behavior.
//
// It is embedded in the configs of packages that retry (outbox, saga, metering,
// dataprivacy, jobs, webhooks) as well as read from the environment directly,
// which is why the zero value is meaningful: WithDefaults fills it in.
type Config struct {
	Provider string `env:"PROVIDER" json:"provider,omitempty" yaml:"provider,omitempty"`
	// Jitter is how each delay is spread, so that processes which failed
	// together do not retry together: JitterEqual (the default), JitterFull or
	// JitterNone.
	Jitter       string          `env:"JITTER"        json:"jitter,omitempty"       yaml:"jitter,omitempty"`
	MaxAttempts  uint            `env:"MAX_ATTEMPTS"  json:"maxAttempts,omitempty"  yaml:"maxAttempts,omitempty"`
	InitialDelay config.Duration `env:"INITIAL_DELAY" json:"initialDelay,omitempty" yaml:"initialDelay,omitempty"`
	MaxDelay     config.Duration `env:"MAX_DELAY"     json:"maxDelay,omitempty"     yaml:"maxDelay,omitempty"`
	Multiplier   float64         `env:"MULTIPLIER"    json:"multiplier,omitempty"   yaml:"multiplier,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
// It never modifies cfg.
//
// Only an unset field is defaulted. A value that is set and nonsensical — a
// negative delay, or a Multiplier below 1 that would shrink the backoff — is
// left as it is for ValidateWithContext to refuse, rather than quietly replaced
// by a default the operator did not ask for.
func (cfg Config) WithDefaults() Config {
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = defaultMaxAttempts
	}

	if cfg.InitialDelay == 0 {
		cfg.InitialDelay = config.Duration(defaultInitialDelay)
	}

	if cfg.MaxDelay == 0 {
		cfg.MaxDelay = config.Duration(defaultMaxDelay)
	}

	if cfg.Multiplier == 0 {
		cfg.Multiplier = defaultMultiplier
	}

	if cfg.Jitter == "" {
		cfg.Jitter = defaultJitter
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied, so the zero
// value is valid.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved, resolved.fieldRules()...)
}

// validate is ValidateWithContext for the constructors that take no context.
// The rules read nothing a context would carry.
func (cfg *Config) validate() error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStruct(&resolved, resolved.fieldRules()...)
}

// fieldRules are the rules both validators apply to a defaulted config.
func (cfg *Config) fieldRules() []*validation.FieldRules {
	return []*validation.FieldRules{
		validation.Field(&cfg.Provider, validation.In(providers...)),
		validation.Field(&cfg.MaxAttempts, validation.Min(uint(1))),
		// Positive rather than a floor: once defaults are applied the only way to
		// fail this is to have set a negative delay, and that — not a short
		// one — is what is nonsensical.
		validation.Field(&cfg.InitialDelay, validation.Min(time.Duration(1))),
		validation.Field(&cfg.MaxDelay, validation.Min(time.Duration(1))),
		validation.Field(&cfg.Multiplier, validation.Min(1.0)),
		validation.Field(&cfg.Jitter, validation.In(JitterEqual, JitterFull, JitterNone)),
	}
}
