package ssm

import (
	"context"
	"fmt"
	"strings"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/secrets"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
)

const name = "ssm_secret_source"

// GetParameterAPI is the SSM GetParameter call, in this module's terms rather
// than the SDK's, so an AWS SDK release cannot change this package's API.
// NewSecretSource builds one over the SDK's client when it is given none; a
// caller holding a configured *ssm.Client of its own satisfies it with a few
// lines, as the package doc shows.
//
// GetParameter returns the value of the parameter with the given fully
// resolved name, decrypted: a SecureString comes back in plaintext. A
// parameter that does not exist is reported as an error that errors.Is
// secrets.ErrSecretNotFound; every other error is returned as the service
// reported it.
type GetParameterAPI interface {
	GetParameter(ctx context.Context, name string) (string, error)
}

// SecretSource reads secrets from AWS SSM Parameter Store. It is exported, and
// returned by NewSecretSource, so a caller can depend on this source rather
// than on the interface every provider shares — and so reason about what this
// one alone does: reach one parameter prefix over the network, per lookup.
type SecretSource struct {
	o11y          observability.Observer
	lookupCounter metrics.Int64Counter
	errorCounter  metrics.Int64Counter
	latencyHist   metrics.Float64Histogram
	client        GetParameterAPI
	prefix        string
}

// NewSecretSource creates a SecretSource backed by AWS SSM Parameter Store.
// If client is nil, a new client is created using the default credential chain.
func NewSecretSource(ctx context.Context, cfg *Config, client GetParameterAPI, opts ...Option) (*SecretSource, error) {
	if cfg == nil {
		return nil, errors.New("ssm secret source: config is required")
	}
	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "ssm secret source")
	}

	o := newOptions(opts)
	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	lookupCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_lookups", name))
	if err != nil {
		return nil, errors.Wrap(err, "creating lookup counter")
	}

	errorCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_errors", name))
	if err != nil {
		return nil, errors.Wrap(err, "creating error counter")
	}

	latencyHist, err := mp.NewFloat64Histogram(fmt.Sprintf("%s_latency_ms", name))
	if err != nil {
		return nil, errors.Wrap(err, "creating latency histogram")
	}

	if client != nil {
		return &SecretSource{
			o11y:          observability.NewObserver(name, o.logger, o.tracerProvider),
			lookupCounter: lookupCounter,
			errorCounter:  errorCounter,
			latencyHist:   latencyHist,
			client:        client,
			prefix:        cfg.Prefix,
		}, nil
	}

	awsCfg, loadErr := config.LoadDefaultConfig(ctx, config.WithRegion(cfg.Region))
	if loadErr != nil {
		return nil, errors.Wrap(loadErr, "ssm secret source: loading aws config")
	}

	return &SecretSource{
		o11y:          observability.NewObserver(name, o.logger, o.tracerProvider),
		lookupCounter: lookupCounter,
		errorCounter:  errorCounter,
		latencyHist:   latencyHist,
		client:        &sdkClient{api: ssm.NewFromConfig(awsCfg)},
		prefix:        cfg.Prefix,
	}, nil
}

// GetSecret returns the named parameter, under the configured prefix if there is
// one. With a prefix configured, a name beginning "/" is rejected with
// secrets.ErrNameOutsideScope.
func (s *SecretSource) GetSecret(ctx context.Context, name string) (string, error) {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	defer op.Time(ctx, nil, s.latencyHist)()

	paramName, err := s.resolveName(name)
	if err != nil {
		op.Set(keys.SecretNameKey, name)
		s.errorCounter.Add(ctx, 1)

		return "", op.Error(err, "resolving parameter name %q", name)
	}

	op.Set(keys.SecretNameKey, paramName)

	// A missing parameter arrives already carrying secrets.ErrSecretNotFound:
	// that is GetParameterAPI's contract, and sdkClient is where the SDK's
	// ParameterNotFound is translated into it.
	value, err := s.client.GetParameter(ctx, paramName)
	if err != nil {
		s.errorCounter.Add(ctx, 1)

		return "", op.Error(err, "getting parameter %q", name)
	}

	s.lookupCounter.Add(ctx, 1)

	return value, nil
}

func (s *SecretSource) Close() error {
	return nil
}

// Shutdown is Close under the name a do container calls.
func (s *SecretSource) Shutdown(context.Context) error {
	return s.Close()
}

func (s *SecretSource) resolveName(name string) (string, error) {
	if s.prefix == "" {
		return name, nil
	}

	if strings.HasPrefix(name, "/") {
		return "", secrets.ErrNameOutsideScope
	}

	// SSM parameter names are '/'-delimited hierarchies; join with exactly one
	// separator so Prefix="/app" + "db_password" resolves to "/app/db_password"
	// rather than "/appdb_password".
	return strings.TrimSuffix(s.prefix, "/") + "/" + name, nil
}

// Ensure SecretSource implements secrets.SecretSource.
var _ secrets.SecretSource = (*SecretSource)(nil)
