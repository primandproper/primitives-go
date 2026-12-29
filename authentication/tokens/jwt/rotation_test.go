package jwt

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"

	"github.com/golang-jwt/jwt/v5"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

var (
	rotationKey1 = tokens.SigningKey(bytes.Repeat([]byte{1}, 32))
	rotationKey2 = tokens.SigningKey(bytes.Repeat([]byte{2}, 32))
)

// newRotationIssuer builds an issuer whose issuer and audience are always the
// same, so that two of them differ only in their keys.
func newRotationIssuer(t *testing.T, current tokens.KeyID, keys tokens.Keyset, opts ...Option) *Issuer {
	t.Helper()

	s, err := NewIssuer("platform-test", "rotation", current, keys, opts...)
	must.NoError(t, err)

	return s
}

func mustIssue(t *testing.T, s tokens.Issuer) string {
	t.Helper()

	token, _, err := s.IssueToken(t.Context(), exampleSubject, exampleExpiry, nil)
	must.NoError(t, err)

	return token
}

// headerOf decodes a token's header without verifying anything.
func headerOf(t *testing.T, token string) map[string]any {
	t.Helper()

	encoded, _, _ := strings.Cut(token, ".")
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	must.NoError(t, err)

	var header map[string]any
	must.NoError(t, json.Unmarshal(raw, &header))

	return header
}

func kidOf(t *testing.T, token string) string {
	t.Helper()

	kid, ok := headerOf(t, token)["kid"].(string)
	must.True(t, ok)

	return kid
}

// renameKey rewrites the key a token names, leaving its signature alone.
func renameKey(t *testing.T, token, keyID string) string {
	t.Helper()

	header := headerOf(t, token)
	header["kid"] = keyID

	raw, err := json.Marshal(header)
	must.NoError(t, err)

	_, rest, _ := strings.Cut(token, ".")

	return base64.RawURLEncoding.EncodeToString(raw) + "." + rest
}

func TestIssuer_rotation(T *testing.T) {
	T.Parallel()

	T.Run("a token outlives its key ceasing to be current", func(t *testing.T) {
		t.Parallel()

		before := newRotationIssuer(t, "k1", tokens.Keyset{"k1": rotationKey1})
		after := newRotationIssuer(t, "k2", tokens.Keyset{"k1": rotationKey1, "k2": rotationKey2})

		oldToken := mustIssue(t, before)
		test.EqOp(t, "k1", kidOf(t, oldToken))

		claims, err := after.ParseToken(t.Context(), oldToken)
		must.NoError(t, err)
		test.EqOp(t, exampleSubject, claims.Subject())

		newToken := mustIssue(t, after)
		test.EqOp(t, "k2", kidOf(t, newToken))

		claims, err = after.ParseToken(t.Context(), newToken)
		must.NoError(t, err)
		test.EqOp(t, exampleSubject, claims.Subject())
	})

	T.Run("a token naming a retired key is rejected", func(t *testing.T) {
		t.Parallel()

		before := newRotationIssuer(t, "k1", tokens.Keyset{"k1": rotationKey1})
		after := newRotationIssuer(t, "k2", tokens.Keyset{"k2": rotationKey2})

		claims, err := after.ParseToken(t.Context(), mustIssue(t, before))
		test.ErrorIs(t, err, tokens.ErrUnknownKeyID)
		test.Nil(t, claims)
	})

	// The material is still held, under another name, so anything that tried
	// every key would accept these.
	T.Run("no other key is tried", func(t *testing.T) {
		t.Parallel()

		before := newRotationIssuer(t, "k1", tokens.Keyset{"k1": rotationKey1})
		after := newRotationIssuer(t, "renamed", tokens.Keyset{"renamed": rotationKey1})

		claims, err := after.ParseToken(t.Context(), mustIssue(t, before))
		test.ErrorIs(t, err, tokens.ErrUnknownKeyID)
		test.Nil(t, claims)
	})

	// Each is correctly signed by a key that is held.
	for name, kid := range map[string]any{
		"absent":       nil,
		"empty":        "",
		"not a string": 1,
	} {
		T.Run("a kid that is "+name+" is rejected", func(t *testing.T) {
			t.Parallel()

			s := newRotationIssuer(t, "k1", tokens.Keyset{"k1": rotationKey1})

			token := jwt.NewWithClaims(jwt.SigningMethodHS256, validJWTClaims(s))
			if kid != nil {
				token.Header["kid"] = kid
			}

			tokenString, err := token.SignedString([]byte(rotationKey1))
			must.NoError(t, err)

			claims, err := s.ParseToken(t.Context(), tokenString)
			test.ErrorIs(t, err, tokens.ErrUnknownKeyID)
			test.Nil(t, claims)
		})
	}

	T.Run("renaming a token's key fails authentication", func(t *testing.T) {
		t.Parallel()

		s := newRotationIssuer(t, "k1", tokens.Keyset{"k1": rotationKey1, "k2": rotationKey2})

		claims, err := s.ParseToken(t.Context(), renameKey(t, mustIssue(t, s), "k2"))
		test.ErrorIs(t, err, jwt.ErrTokenSignatureInvalid)
		test.False(t, errors.Is(err, tokens.ErrUnknownKeyID))
		test.Nil(t, claims)
	})

	// Both IDs hold the same material, so the only thing wrong with the token is
	// the rewritten ID.
	T.Run("the key ID is itself authenticated", func(t *testing.T) {
		t.Parallel()

		s := newRotationIssuer(t, "k1", tokens.Keyset{"k1": rotationKey1, "k2": rotationKey1})

		claims, err := s.ParseToken(t.Context(), renameKey(t, mustIssue(t, s), "k2"))
		test.ErrorIs(t, err, jwt.ErrTokenSignatureInvalid)
		test.Nil(t, claims)
	})

	T.Run("later changes to the caller's keyset have no effect", func(t *testing.T) {
		t.Parallel()

		material := bytes.Clone(rotationKey1)
		keys := tokens.Keyset{"k1": material}
		s := newRotationIssuer(t, "k1", keys)
		token := mustIssue(t, s)

		clear(material)
		clear(keys)

		_, err := s.ParseToken(t.Context(), token)
		test.NoError(t, err)
	})
}

func TestNewIssuer_rejectsAnUnusableKeyset(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		want    error
		keys    tokens.Keyset
		current tokens.KeyID
	}{
		"nil keyset":               {current: "k1", want: platformerrors.ErrEmptyInputParameter},
		"empty keyset":             {current: "k1", keys: tokens.Keyset{}, want: platformerrors.ErrEmptyInputParameter},
		"current not in the set":   {current: "k2", keys: tokens.Keyset{"k1": rotationKey1}, want: platformerrors.ErrUnrecognizedInputValue},
		"empty current":            {current: "", keys: tokens.Keyset{"k1": rotationKey1}, want: platformerrors.ErrEmptyInputParameter},
		"empty key ID":             {current: "k1", keys: tokens.Keyset{"k1": rotationKey1, "": rotationKey2}, want: platformerrors.ErrEmptyInputParameter},
		"empty key ID as current":  {current: "", keys: tokens.Keyset{"": rotationKey1}, want: platformerrors.ErrEmptyInputParameter},
		"key ID that is not UTF-8": {current: "\xff", keys: tokens.Keyset{"\xff": rotationKey1}, want: platformerrors.ErrUnrecognizedInputValue},
		"short key":                {current: "k1", keys: tokens.Keyset{"k1": rotationKey1[:31]}, want: platformerrors.ErrUnrecognizedInputValue},
		"short key not current":    {current: "k1", keys: tokens.Keyset{"k1": rotationKey1, "k0": rotationKey2[:16]}, want: platformerrors.ErrUnrecognizedInputValue},
		"empty key not current":    {current: "k1", keys: tokens.Keyset{"k1": rotationKey1, "k0": nil}, want: platformerrors.ErrEmptyInputParameter},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			s, err := NewIssuer("platform-test", t.Name(), tc.current, tc.keys)
			test.ErrorIs(t, err, tc.want)
			test.Nil(t, s)
		})
	}
}

// meteredProvider records its Int64 counters into a real meter, where their
// attributes can be read back.
type meteredProvider struct {
	metrics.Provider
	meter metric.Meter
}

func (p meteredProvider) NewInt64Counter(name string, options ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
	return p.meter.Int64Counter(name, options...)
}

// countsByKey reads a counter's value for each key ID attribute. Points with no
// such attribute are under the empty string.
func countsByKey(t *testing.T, data *metricdata.ResourceMetrics, name string) map[string]int64 {
	t.Helper()

	counts := map[string]int64{}

	for i := range data.ScopeMetrics {
		for j := range data.ScopeMetrics[i].Metrics {
			m := &data.ScopeMetrics[i].Metrics[j]
			if m.Name != name {
				continue
			}

			sum, ok := m.Data.(metricdata.Sum[int64])
			must.True(t, ok)

			for _, point := range sum.DataPoints {
				id, _ := point.Attributes.Value(attribute.Key("token.key.id"))
				counts[id.AsString()] += point.Value
			}
		}
	}

	return counts
}

func TestIssuer_countsParsesPerKey(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		reader := sdkmetric.NewManualReader()
		provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

		both := tokens.Keyset{"k1": rotationKey1, "k2": rotationKey2}
		old := newRotationIssuer(t, "k1", both)
		stranger := newRotationIssuer(t, "attacker-chosen", tokens.Keyset{"attacker-chosen": rotationKey1})
		s := newRotationIssuer(t, "k2", both, WithMetricsProvider(meteredProvider{Provider: metricsnoop.NewMetricsProvider(), meter: provider.Meter("test")}))

		for _, token := range []string{
			mustIssue(t, old),
			mustIssue(t, s),
			mustIssue(t, s),
			renameKey(t, mustIssue(t, s), "k1"), // fails, having selected k1
			mustIssue(t, stranger),              // names no held key
			"nonsense",                          // names nothing at all
		} {
			_, _ = s.ParseToken(t.Context(), token)
		}

		var data metricdata.ResourceMetrics
		must.NoError(t, reader.Collect(t.Context(), &data))

		// The ID a stranger's token gave must not become a label.
		test.Eq(t, map[string]int64{"k1": 2, "k2": 2, "": 2}, countsByKey(t, &data, "jwt_issuer_parse_requests"))
		test.Eq(t, map[string]int64{"k1": 1, "": 2}, countsByKey(t, &data, "jwt_issuer_parse_errors"))
	})
}
