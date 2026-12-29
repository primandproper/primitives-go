package keyring

import (
	"context"
	"fmt"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/secrets"

	gokeyring "github.com/zalando/go-keyring"
)

const name = "keyring_secret_source"

var (
	_ secrets.SecretSource = (*SecretSource)(nil)
	_ secrets.SecretWriter = (*SecretSource)(nil)
)

// store is the slice of go-keyring this package calls. It is held on
// SecretSource rather than reached through go-keyring's package functions so a
// test can substitute a fake: go-keyring's own MockInit swaps a package global,
// which is not safe beside t.Parallel(), and a test must never reach the
// credential store of the machine it runs on. DeleteAll is deliberately absent.
type store interface {
	Get(service, user string) (string, error)
	Set(service, user, password string) error
	Delete(service, user string) error
}

// osStore is the store backed by the operating system's credential store.
type osStore struct{}

func (osStore) Get(service, user string) (string, error) {
	return gokeyring.Get(service, user)
}

func (osStore) Set(service, user, password string) error {
	return gokeyring.Set(service, user, password)
}

func (osStore) Delete(service, user string) error {
	return gokeyring.Delete(service, user)
}

// SecretSource reads and writes secrets in the operating system's credential
// store, under the one service name it was constructed with. It is exported,
// and returned by NewSecretSource, so a caller can depend on this source rather
// than on the interfaces it satisfies — and so hold, in one value, both the
// read end every provider shares and the write end only this one has.
type SecretSource struct {
	o11y          observability.Observer
	store         store
	lookupCounter metrics.Int64Counter
	errCounter    metrics.Int64Counter
	latencyHist   metrics.Float64Histogram
	service       string
}

// NewSecretSource returns a SecretSource over the operating system's credential
// store, addressing every secret under service. An empty service is a wrapped
// errors.ErrEmptyInputParameter.
func NewSecretSource(service string, opts ...Option) (*SecretSource, error) {
	if service == "" {
		return nil, errors.Wrap(errors.ErrEmptyInputParameter, "keyring secret source: service name")
	}

	o := newOptions(opts)
	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	lookupCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_lookups", name))
	if err != nil {
		return nil, errors.Wrap(err, "creating lookup counter")
	}

	errCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_lookup_errors", name))
	if err != nil {
		return nil, errors.Wrap(err, "creating lookup error counter")
	}

	latencyHist, err := mp.NewFloat64Histogram(fmt.Sprintf("%s_latency_ms", name))
	if err != nil {
		return nil, errors.Wrap(err, "creating latency histogram")
	}

	return &SecretSource{
		o11y:          observability.NewObserver(name, o.logger, o.tracerProvider),
		store:         osStore{},
		lookupCounter: lookupCounter,
		errCounter:    errCounter,
		latencyHist:   latencyHist,
		service:       service,
	}, nil
}

// GetSecret reads the secret stored under name. A secret that is not there
// returns an error matching secrets.ErrSecretNotFound; any other error means the
// credential store could not be asked.
func (s *SecretSource) GetSecret(ctx context.Context, name string) (string, error) {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	// NOTE: only the secret's name is observed, never its value.
	op.Set(keys.SecretNameKey, name)

	defer op.Time(ctx, nil, s.latencyHist)()

	if err := precheck(ctx, name); err != nil {
		s.errCounter.Add(ctx, 1)
		return "", op.Error(err, "reading secret")
	}

	value, err := s.store.Get(s.service, name)
	if err != nil {
		s.errCounter.Add(ctx, 1)
		return "", op.Error(mapNotFound(err), "reading secret %q", name)
	}

	// Counted only on success, so _lookups means secrets resolved, as it does
	// for every other secret source.
	s.lookupCounter.Add(ctx, 1)

	return value, nil
}

// SetSecret stores value under name, overwriting whatever was there. An empty
// value is rejected and nothing is written.
func (s *SecretSource) SetSecret(ctx context.Context, name, value string) error {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	// NOTE: only the secret's name is observed, never its value.
	op.Set(keys.SecretNameKey, name)

	if err := precheck(ctx, name); err != nil {
		return op.Error(err, "storing secret")
	}

	if value == "" {
		return op.Error(
			errors.Wrap(errors.ErrEmptyInputParameter, "secret value"),
			"storing secret %q", name,
		)
	}

	if err := s.store.Set(s.service, name, value); err != nil {
		return op.Error(err, "storing secret %q", name)
	}

	op.Logger().Info("secret stored")

	return nil
}

// DeleteSecret removes the secret stored under name. A secret that is not there
// returns an error matching secrets.ErrSecretNotFound.
func (s *SecretSource) DeleteSecret(ctx context.Context, name string) error {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	op.Set(keys.SecretNameKey, name)

	if err := precheck(ctx, name); err != nil {
		return op.Error(err, "deleting secret")
	}

	if err := s.store.Delete(s.service, name); err != nil {
		return op.Error(mapNotFound(err), "deleting secret %q", name)
	}

	op.Logger().Info("secret deleted")

	return nil
}

// Close returns nil. The credential store is reached per call, and nothing is
// held open between them.
func (s *SecretSource) Close() error {
	s.o11y.Logger().Debug("closing keyring secret source")
	return nil
}

// Shutdown is Close under the name a do container calls.
func (s *SecretSource) Shutdown(context.Context) error {
	return s.Close()
}

// precheck refuses a call the credential store should never see: one with no
// name, or one whose caller has already given up. go-keyring takes no context,
// so a done context is honored here, before the call, or not at all.
func precheck(ctx context.Context, name string) error {
	if name == "" {
		return errors.Wrap(errors.ErrEmptyInputParameter, "secret name")
	}

	return ctx.Err()
}

// mapNotFound translates go-keyring's not-found into secrets.ErrSecretNotFound,
// so a caller can tell "no such secret" from "could not reach the store"
// without knowing which provider it got. The original stays joined in, so it
// still matches under errors.Is; every other error passes through as it came.
func mapNotFound(err error) error {
	if errors.Is(err, gokeyring.ErrNotFound) {
		return errors.Join(secrets.ErrSecretNotFound, err)
	}

	return err
}
