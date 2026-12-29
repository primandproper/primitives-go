/*
Package capitalism provides a payment management interface for handling subscription plans and payment provider webhooks.

Both directions of the seam are this module's own vocabulary, so that a consumer
depends on payments rather than on a payment processor. Outbound, PaymentManager
creates customers, charges and subscriptions and cancels the last, and
UsageReporter lets metering reach a provider's usage API without importing the
provider's SDK. Inbound, WebhookHandler.HandleEventWebhook returns an Event carrying a
SubscriptionStatus, so that mapping a processor's words onto a standing happens
once per adapter instead of once per consumer; capitalism/stripe holds the
Stripe table. It carries the period that standing is paid through alongside it,
because a status a consumer cannot date is a status it has to guess an expiry
for.

WebhookHandler and PaymentManager are two interfaces because a provider may have
only one of the directions. RevenueCat implements WebhookHandler alone, so using
it for an outbound call does not compile. capitalism/stripe implements both on one
type.

That inbound vocabulary is not identity.BillingStatus, and neither replaces the
other. SubscriptionStatus is what the processor reports; identity.BillingStatus
is the coarse standing an application gates on, including a suspension no
processor knows about. Which reported status means an account is still entitled
is policy, so the mapping from one to the other lives with the application that
holds the policy — identity stores the answer, this package supplies a closed
set to derive it from, and nothing here imports identity.

Where the reported status is stored is
github.com/primandproper/primitives-go/v3/billing, along with the catalog, the
one-time sales and the ledger of payment attempts. That is a separate package
rather than a table here, and the split is the same one this paragraph draws: a
subscription row is a fact a processor owns, restated so that deciding an
account's standing is a read rather than a call to the provider on a request
path, and every judgement about what that fact means stays outside both packages.
Nothing here imports it either.
*/
package capitalism
