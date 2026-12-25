package stripe

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/webhooks/inbound"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/stripe/stripe-go/v87/webhook"
	"pgregory.net/rapid"
)

// jsonValue draws any JSON value nested at most depth deep: what Stripe could put in a field
// this package has never heard of.
//
// Floats are drawn from a finite range because NaN and the infinities have no JSON spelling,
// so no delivery can carry one.
func jsonValue(depth int) *rapid.Generator[any] {
	leaves := []*rapid.Generator[any]{
		rapid.Just[any](nil),
		rapid.Map(rapid.Bool(), func(v bool) any { return v }),
		rapid.Map(rapid.Int64(), func(v int64) any { return v }),
		rapid.Map(rapid.Float64Range(-1e9, 1e9), func(v float64) any { return v }),
		rapid.Map(rapid.String(), func(v string) any { return v }),
	}

	if depth == 0 {
		return rapid.OneOf(leaves...)
	}

	return rapid.OneOf(append(leaves,
		rapid.Map(rapid.SliceOfN(jsonValue(depth-1), 0, 3), func(v []any) any { return v }),
		rapid.Map(rapid.MapOfN(rapid.String(), jsonValue(depth-1), 0, 3), func(v map[string]any) any { return v }),
	)...)
}

// addUnknownFields sets up to three drawn fields on object, none of them named in reserved
// and each prefixed with prefix.
func addUnknownFields(rt *rapid.T, label, prefix string, object map[string]any, reserved ...string) {
	fields := rapid.MapOfN(rapid.StringMatching(`[a-z][a-z0-9_]{0,15}`), jsonValue(2), 0, 3).Draw(rt, label)

	for name, value := range fields {
		name = prefix + name

		skip := false
		for _, r := range reserved {
			skip = skip || name == r
		}

		if !skip {
			object[name] = value
		}
	}
}

// TestProperty_PaymentManager_HandleEventWebhook_IgnoresUnknownFields checks that a delivery
// means the same thing whatever Stripe adds to it.
//
// Fields are drawn onto every level of a basil-shaped subscription event: the envelope, its
// request, its data, the subscription and its item. At the levels this package reads none of
// — the envelope apart from id, type and data, and everything under request and data apart
// from data.object — the names are arbitrary, so a field the SDK knows arriving in a shape it
// does not is covered too. On the subscription and its item, which go through stripe-go's own
// types, they are prefixed to stay clear of the fields those types decode: a field Stripe
// already defines changing type is a breaking change Stripe does not make within a version.
func TestProperty_PaymentManager_HandleEventWebhook_IgnoresUnknownFields(t *testing.T) {
	t.Parallel()

	pm, secret := newWebhookManager(t)

	want, err := pm.HandleEventWebhook(signedRawWebhookRequest(t, secret, []byte(basilSubscriptionEvent)))
	must.NoError(t, err)
	must.NotNil(t, want.Subscription)

	rapid.Check(t, func(rt *rapid.T) {
		var event map[string]any
		must.NoError(rt, json.Unmarshal([]byte(basilSubscriptionEvent), &event))

		data, ok := event["data"].(map[string]any)
		must.True(rt, ok)
		request, ok := event["request"].(map[string]any)
		must.True(rt, ok)
		subscription, ok := data["object"].(map[string]any)
		must.True(rt, ok)
		items, ok := subscription["items"].(map[string]any)
		must.True(rt, ok)
		itemList, ok := items["data"].([]any)
		must.True(rt, ok)
		item, ok := itemList[0].(map[string]any)
		must.True(rt, ok)

		addUnknownFields(rt, "envelope", "", event, "id", "type", "data")
		addUnknownFields(rt, "request", "", request)
		addUnknownFields(rt, "data", "", data, "object")
		addUnknownFields(rt, "subscription", "x_", subscription)
		addUnknownFields(rt, "item", "x_", item)

		payload, marshalErr := json.Marshal(event)
		must.NoError(rt, marshalErr)

		signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: secret, Timestamp: time.Now()})
		req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://whatever.whocares.gov", bytes.NewReader(signed.Payload))
		must.NoError(rt, reqErr)
		req.Header.Set(inbound.StripeSignatureHeader, signed.Header)

		got, handleErr := pm.HandleEventWebhook(req)
		must.NoError(rt, handleErr)
		must.NotNil(rt, got)
		must.NotNil(rt, got.Subscription)

		test.EqOp(rt, want.ID, got.ID)
		test.EqOp(rt, want.Type, got.Type)
		test.Eq(rt, *want.Subscription, *got.Subscription)
	})
}
