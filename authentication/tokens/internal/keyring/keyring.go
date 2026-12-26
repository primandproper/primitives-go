// Package keyring holds the keys a token provider mints and verifies under, and
// picks between them by the key ID a token names.
//
// The providers differ in where a token carries that ID and in what a key is.
// What makes a keyset usable, what happens to a token naming a key that is not
// held, and how parses are counted are the same for all of them, and live here
// so that they stay the same.
package keyring

import (
	"context"
	"unicode/utf8"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// IDAttribute labels spans, logs, and the parse counters with a key ID.
const IDAttribute = "token.key.id"

type (
	// Key is one held key, in the form K its provider uses it in.
	Key[K any] struct {
		// attrs is built once, because the ID never changes.
		attrs    metric.MeasurementOption
		Material K
		ID       tokens.KeyID
	}

	// Ring is a set of keys, one of them current.
	Ring[K any] struct {
		parses  *metrics.OperationSet
		byID    map[tokens.KeyID]*Key[K]
		current *Key[K]
	}
)

// New builds a Ring from keys, passing each one's material through build, which
// also decides whether its length is acceptable.
//
// name is the provider's instrument prefix. The parse metrics are recorded under
// name + "_parse".
func New[K any](
	name string,
	current tokens.KeyID,
	keys tokens.Keyset,
	build func(tokens.SigningKey) (K, error),
	metricsProvider metrics.Provider,
) (*Ring[K], error) {
	if len(keys) == 0 {
		return nil, errors.Wrap(errors.ErrEmptyInputParameter, "token keyset")
	}

	byID := make(map[tokens.KeyID]*Key[K], len(keys))

	for id, material := range keys {
		// The empty ID is what a token naming no key looks up, so a ring that
		// held one would accept such a token.
		if id == "" {
			return nil, errors.Wrap(errors.ErrEmptyInputParameter, "token key ID")
		}

		// A JWT header is JSON, which would replace the invalid bytes and leave
		// the token naming a key nobody holds.
		if !utf8.ValidString(string(id)) {
			return nil, errors.Wrapf(errors.ErrUnrecognizedInputValue, "token key ID %q is not valid UTF-8", id)
		}

		key, err := build(material)
		if err != nil {
			return nil, errors.Wrapf(err, "key %q", id)
		}

		byID[id] = &Key[K]{
			ID:       id,
			Material: key,
			attrs:    metric.WithAttributes(attribute.String(IDAttribute, string(id))),
		}
	}

	if current == "" {
		return nil, errors.Wrap(errors.ErrEmptyInputParameter, "current token key ID")
	}

	currentKey, ok := byID[current]
	if !ok {
		return nil, errors.Wrapf(errors.ErrUnrecognizedInputValue, "current token key ID %q is not in the keyset", current)
	}

	parses, err := metrics.NewOperationSet(metricsProvider, name+"_parse")
	if err != nil {
		return nil, err
	}

	return &Ring[K]{byID: byID, current: currentKey, parses: parses}, nil
}

// Current returns the key new tokens are minted under.
func (r *Ring[K]) Current() *Key[K] {
	return r.current
}

// Select returns the key with the given ID, or tokens.ErrUnknownKeyID. It never
// falls back to another key.
//
// id comes from a token that has not been authenticated, so it is not put in the
// error.
func (r *Ring[K]) Select(id tokens.KeyID) (*Key[K], error) {
	key, ok := r.byID[id]
	if !ok {
		return nil, tokens.ErrUnknownKeyID
	}

	return key, nil
}

// Latency is the histogram parses are timed into.
func (r *Ring[K]) Latency() metrics.Float64Histogram {
	return r.parses.Latency
}

// CountParse counts one finished parse, and its failure if err is not nil, under
// the key it selected.
//
// key is nil for a parse that selected none, which is counted without a key ID.
// Labeling it with the ID the token gave would let anyone who can send a token
// create as many time series as they like.
func (r *Ring[K]) CountParse(ctx context.Context, key *Key[K], err error) {
	var opts []metric.AddOption
	if key != nil {
		opts = append(opts, key.attrs)
	}

	r.parses.Attempt(ctx, opts...)

	if err != nil {
		r.parses.Failed(ctx, opts...)
	}
}
