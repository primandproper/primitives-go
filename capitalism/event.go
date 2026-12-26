package capitalism

import "time"

type (
	// Event is a verified inbound webhook delivery, in this module's own
	// vocabulary.
	//
	// It lives here rather than in an adapter package because a consumer wiring
	// a webhook endpoint should not have to import capitalism/stripe to name the
	// thing its handler receives — that is the same binding UsageReporter was
	// shaped to avoid on the way out. The adapters translate; nothing about this
	// type is provider-specific.
	//
	// Payload stays raw for the same reason it always was: typing it on a
	// provider SDK would pin every consumer of this module to that SDK's exact
	// major, and turn each of its major bumps into a breaking change for callers
	// who never mention the provider. Subscription covers the one thing a
	// consumer should not have to decode provider JSON to learn; anything richer
	// is decoded from Payload, with whatever SDK version the consumer chooses,
	// on its own schedule.
	Event struct {
		// Subscription is the subscription standing this delivery reports, or
		// nil when the event carries none.
		//
		// It is a pointer, and nil is a third case rather than a stand-in for
		// SubscriptionStatusUnknown: "this event is not about a subscription"
		// (a succeeded payment intent, an updated account) and "this event is
		// about a subscription whose status we could not place" are different
		// facts, and a consumer that reconciles billing on the second must not
		// be handed the first.
		Subscription *SubscriptionState

		// ID is the provider's event identifier, stable for deduplication.
		ID string

		// Type is the provider's own event type, e.g. "payment_intent.succeeded".
		// It is deliberately not mapped onto a vocabulary of this module's own:
		// unlike a subscription status, the event type space is open-ended, and
		// a consumer switching on it has already accepted that it is reading the
		// provider's words.
		Type string

		// Payload is the raw JSON of the event's data object, exactly as it
		// arrived.
		Payload []byte
	}

	// SubscriptionState is what a delivery says about one subscription.
	//
	// It carries the identifiers alongside the status because a status with
	// nothing attached is not actionable: an application updating an account's
	// billing needs to know whose standing moved, and the alternative is
	// re-decoding the payload with a provider SDK to find out — which is the
	// work this type exists to remove.
	SubscriptionState struct {
		// CurrentPeriodStart and CurrentPeriodEnd bound the period the
		// subscription is currently paid through, and are nil where the
		// delivery reported no boundary.
		//
		// They are here because a status on its own is not enough to store. A
		// consumer reconciling this into a subscription row of its own has to
		// record when entitlement runs out, and with nothing to copy it invents
		// one — `now.AddDate(0, 1, 0) // approximate` is what that looks like in
		// practice, and it is wrong for every plan that is not monthly and for
		// every renewal that did not land today. Both providers report the
		// period on every subscription event, so the guess was never for want of
		// the fact.
		//
		// They are pointers, and independent of each other, because absent and
		// zero are different answers and a half-bounded period is a real one.
		// Stripe reports both ends on every subscription; RevenueCat reports a
		// purchase time and no expiry for an entitlement that does not lapse,
		// which is a period that begins and does not end. Rendering that as a
		// zero time would say it ended in 1970, and that is the reading that
		// revokes access.
		//
		// Both are UTC. The providers report epoch integers, which carry no
		// zone, and resolving them against whichever zone the decoding process
		// happens to run in would leave the same delivery meaning different
		// things on two machines.
		CurrentPeriodStart *time.Time
		CurrentPeriodEnd   *time.Time

		// GracePeriodEnd is when the store's grace period for a failed renewal
		// runs out, in UTC, and is nil where the delivery did not report one.
		//
		// Nil says nothing about whether a grace period exists. RevenueCat
		// reports the boundary on BILLING_ISSUE only, and not for every store,
		// while the CANCELLATION it sends for the same failure never carries
		// it — and the two can arrive in either order. A consumer storing this
		// therefore keeps the value it has when a SubscriptionStatusPastDue
		// delivery reports none, and discards it once the status moves on.
		// Stripe has no such field, so it is always nil there.
		//
		// It is not an instruction to revoke. The provider sends an event when
		// access ends, and that is what moves Status to
		// SubscriptionStatusCanceled.
		GracePeriodEnd *time.Time

		// ID is the provider's subscription identifier.
		ID string

		// CustomerID is the provider-side customer the subscription bills, which
		// is the handle an application stores against its own account. It is
		// empty when the delivery did not name one.
		CustomerID string

		// PriceID and ProductID name what the subscription buys, in the
		// provider's own identifiers, and are empty where the delivery reported
		// none.
		//
		// They are here because a status and a customer say whose standing moved
		// but not in what. A consumer opening a subscription row of its own has
		// to place it against one of its own billing products, and the
		// provider's price or product identifier is the only fact in the
		// delivery it can map from — without them, placing a new subscription
		// means re-decoding Payload with the provider's SDK, which is the work
		// this type exists to remove.
		//
		// They are two fields rather than one because the providers draw the
		// line in different places, and a consumer maps whichever one its own
		// catalog is keyed on. Stripe reports both: a price is one way of paying
		// for a product (monthly, yearly, per seat), so two prices of one product
		// share a ProductID and differ in PriceID. RevenueCat reports a store
		// product and no price object, so PriceID stays empty there.
		//
		// A Stripe subscription can carry several items, each with its own price.
		// Each field is set only when every item agrees on it — one item, or
		// several that share a product — and is empty when they disagree,
		// because handing over the first of several would be a guess presented
		// as a fact, and a consumer that places on it bills the wrong thing.
		// Such a subscription is still fully described in Payload.
		PriceID   string
		ProductID string

		// Status is the provider's reported status, mapped onto this module's
		// vocabulary. It is SubscriptionStatusUnknown when the adapter did not
		// recognize what the provider reported.
		Status SubscriptionStatus

		// ProviderStatus is the status exactly as the provider spelled it.
		//
		// It is kept even when Status is known, because it is what makes an
		// unrecognized status diagnosable: a consumer that logs an unknown
		// status can say which word it was, and the fix is one entry in the
		// adapter's mapping table rather than a bisect through provider JSON.
		ProviderStatus string
	}
)
