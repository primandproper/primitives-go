package gcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/secrets"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
)

const name = "gcp_secret_source"

const (
	secretVersionLatest = "latest"
	projectsPrefix      = "projects/"

	projectIDKey = "project.id"
)

// SecretVersionAccessor is the Secret Manager AccessSecretVersion call, in this
// module's terms rather than the SDK's, so a Secret Manager SDK release cannot
// change this package's API. NewSecretSource builds one over the SDK's client
// when it is given none; a caller holding a configured *secretmanager.Client of
// its own satisfies it with a few lines, as the package doc shows.
//
// AccessSecretVersion returns the payload of the secret version with the given
// full resource name (projects/{project}/secrets/{secret}/versions/{version}).
// A version that does not exist, or a response that carries no payload, is
// reported as an error that errors.Is secrets.ErrSecretNotFound; every other
// error is returned as the service reported it. A payload of zero bytes is an
// empty value and a nil error. Close releases the client.
type SecretVersionAccessor interface {
	AccessSecretVersion(ctx context.Context, name string) ([]byte, error)
	Close() error
}

var _ secrets.SecretSource = (*SecretSource)(nil)

// SecretSource reads secrets from GCP Secret Manager. It is exported, and
// returned by NewSecretSource, so a caller can depend on this source rather
// than on the interface every provider shares — and so reason about what this
// one alone does: reach one project over the network, per lookup.
type SecretSource struct {
	o11y          observability.Observer
	lookupCounter metrics.Int64Counter
	errorCounter  metrics.Int64Counter
	latencyHist   metrics.Float64Histogram
	client        SecretVersionAccessor
	projectID     string
	closing       teardown.Once
}

// NewSecretSource creates a SecretSource backed by GCP Secret Manager.
// If client is nil, a new client is created using Application Default Credentials.
func NewSecretSource(ctx context.Context, cfg *Config, client SecretVersionAccessor, opts ...Option) (*SecretSource, error) {
	if cfg == nil {
		return nil, errors.New("gcp secret source: config is required")
	}
	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "gcp secret source")
	}

	o := newOptions(opts)
	// A source is bound to one project, so the project is stated here — which
	// also puts it on the constructor-time and error log lines, not just on the
	// one operation that used to set it.
	o11y := observability.NewObserverWithValues(name, o.logger, o.tracerProvider,
		map[string]any{projectIDKey: cfg.ProjectID})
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
			o11y:          o11y,
			lookupCounter: lookupCounter,
			errorCounter:  errorCounter,
			latencyHist:   latencyHist,
			client:        client,
			projectID:     cfg.ProjectID,
		}, nil
	}

	smClient, smErr := secretmanager.NewClient(ctx)
	if smErr != nil {
		return nil, errors.Wrap(smErr, "gcp secret source: creating client")
	}

	return &SecretSource{
		o11y:          o11y,
		lookupCounter: lookupCounter,
		errorCounter:  errorCounter,
		latencyHist:   latencyHist,
		client:        &sdkClient{api: smClient},
		projectID:     cfg.ProjectID,
	}, nil
}

// GetSecret returns the latest version of the named secret in the configured
// project. A name beginning "projects/" is rejected with
// secrets.ErrNameOutsideScope.
func (g *SecretSource) GetSecret(ctx context.Context, name string) (string, error) {
	ctx, op := g.o11y.Begin(ctx)
	defer op.End()

	defer op.Time(ctx, nil, g.latencyHist)()

	op.Set(keys.SecretNameKey, name)

	resourceName, err := g.resolveName(name)
	if err != nil {
		g.errorCounter.Add(ctx, 1)

		return "", op.Error(err, "resolving secret name %q", name)
	}

	// A missing secret arrives already carrying secrets.ErrSecretNotFound:
	// that is SecretVersionAccessor's contract, and sdkClient is where the
	// SDK's NOT_FOUND and a response with no payload are translated into it.
	data, err := g.client.AccessSecretVersion(ctx, resourceName)
	if err != nil {
		g.errorCounter.Add(ctx, 1)

		return "", op.Error(err, "accessing secret %q", name)
	}

	g.lookupCounter.Add(ctx, 1)

	return string(data), nil
}

// Close closes the Secret Manager client.
func (g *SecretSource) Close() error {
	return g.Shutdown(context.Background())
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done. The two share one release: whichever is called
// first performs it, and both report how it went.
func (g *SecretSource) Shutdown(ctx context.Context) error {
	return g.closing.Do(ctx, g.client.Close)
}

func (g *SecretSource) resolveName(name string) (string, error) {
	if strings.HasPrefix(name, projectsPrefix) {
		return "", secrets.ErrNameOutsideScope
	}

	return fmt.Sprintf("projects/%s/secrets/%s/versions/%s", g.projectID, name, secretVersionLatest), nil
}
