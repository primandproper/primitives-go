package inbound

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	clockmock "github.com/primandproper/primitives-go/v3/clock/mock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestTimestampedHMACVerifier_VerifyDelivery(T *testing.T) {
	T.Parallel()

	const secret = "whsec_test"

	body := []byte(`{"id":"evt_123"}`)

	// The consumer runs a month after the provider signed.
	newVerifier := func(t *testing.T, opts ...VerifierOption) *TimestampedHMACVerifier {
		t.Helper()

		verifier, err := NewStripeVerifier(secret, append([]VerifierOption{WithClock(&clockmock.ClockMock{
			NowFunc: func() time.Time { return signedAt.Add(30 * 24 * time.Hour) },
		})}, opts...)...)
		must.NoError(t, err)

		return verifier
	}

	deliveryAt := func(receivedAt time.Time) *Delivery {
		return &Delivery{
			ReceivedAt: receivedAt,
			Provider:   providerStripe,
			Headers:    signedHeaders(StripeSignatureHeader, timestampedHeader(signedAt, body, secret)),
			Body:       body,
		}
	}

	T.Run("accepts a delivery that was fresh when it was received", func(t *testing.T) {
		t.Parallel()

		verifier := newVerifier(t)

		for _, drift := range []time.Duration{-DefaultTolerance, 0, DefaultTolerance} {
			delivery := deliveryAt(signedAt.Add(drift))

			test.NoError(t, verifier.VerifyDelivery(t.Context(), delivery))
			test.ErrorIs(t, verifier.Verify(t.Context(), delivery.Headers, delivery.Body), ErrStaleSignature)
		}
	})

	T.Run("rejects a delivery that was stale when it was received", func(t *testing.T) {
		t.Parallel()

		verifier := newVerifier(t)

		for _, drift := range []time.Duration{-DefaultTolerance - time.Second, DefaultTolerance + time.Second} {
			test.ErrorIs(t, verifier.VerifyDelivery(t.Context(), deliveryAt(signedAt.Add(drift))), ErrStaleSignature)
		}
	})

	T.Run("keeps the configured tolerance", func(t *testing.T) {
		t.Parallel()

		delivery := deliveryAt(signedAt.Add(time.Hour))

		test.ErrorIs(t, newVerifier(t).VerifyDelivery(t.Context(), delivery), ErrStaleSignature)
		test.NoError(t, newVerifier(t, WithTolerance(2*time.Hour)).VerifyDelivery(t.Context(), delivery))
	})

	T.Run("ReceivedAt wins over a pinned time, which Verify still uses", func(t *testing.T) {
		t.Parallel()

		verifier := newVerifier(t, WithVerificationTime(signedAt))
		stale := deliveryAt(signedAt.Add(time.Hour))

		test.ErrorIs(t, verifier.VerifyDelivery(t.Context(), stale), ErrStaleSignature)
		test.NoError(t, verifier.Verify(t.Context(), stale.Headers, stale.Body))
	})

	// Freshness reads a zero instant as "use the clock", which would accept this one.
	T.Run("rejects a delivery that does not say when it was received", func(t *testing.T) {
		t.Parallel()

		verifier := newVerifier(t, WithVerificationTime(signedAt))

		test.ErrorIs(t, verifier.VerifyDelivery(t.Context(), deliveryAt(time.Time{})), ErrStaleSignature)
	})

	T.Run("still checks the signature", func(t *testing.T) {
		t.Parallel()

		verifier := newVerifier(t)

		tampered := deliveryAt(signedAt)
		tampered.Body = []byte(`{"id":"evt_456"}`)
		test.ErrorIs(t, verifier.VerifyDelivery(t.Context(), tampered), ErrInvalidSignature)

		unsigned := deliveryAt(signedAt)
		unsigned.Headers = nil
		test.ErrorIs(t, verifier.VerifyDelivery(t.Context(), unsigned), ErrInvalidSignature)
	})

	T.Run("refuses a nil delivery", func(t *testing.T) {
		t.Parallel()

		test.ErrorIs(t, newVerifier(t).VerifyDelivery(t.Context(), nil), platformerrors.ErrNilInputParameter)
	})

	T.Run("accepts what a Receiver published, once decoded", func(t *testing.T) {
		t.Parallel()

		var published []*Delivery

		atReceipt, err := NewStripeVerifier(secret, WithVerificationTime(signedAt))
		must.NoError(t, err)

		receiver, err := NewReceiver(atReceipt, capturingPublisher(nil, &published), WithReceiverClock(&clockmock.ClockMock{
			NowFunc:   func() time.Time { return signedAt.Add(time.Second) },
			SinceFunc: func(time.Time) time.Duration { return 0 },
		}))
		must.NoError(t, err)

		res := httptest.NewRecorder()
		receiver.ServeHTTP(res, post(t, body, map[string]string{
			StripeSignatureHeader: timestampedHeader(signedAt, body, secret),
		}))
		must.EqOp(t, http.StatusNoContent, res.Code)
		must.SliceLen(t, 1, published)

		wire, err := json.Marshal(published[0])
		must.NoError(t, err)

		var delivery Delivery
		must.NoError(t, json.Unmarshal(wire, &delivery))

		test.NoError(t, newVerifier(t).VerifyDelivery(t.Context(), &delivery))
	})
}
