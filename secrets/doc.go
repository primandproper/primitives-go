/*
Package secrets provides a secret retrieval interface with implementations for
environment variables, GCP Secret Manager, AWS SSM Parameter Store, Kubernetes
secrets, and the operating system's credential store (secrets/keyring).

SecretSource is deliberately narrow — read one secret by name, close what was
opened — so a caller can be handed any provider and a test can be handed a map.
secrets/mock holds the moq-generated doubles for it and for SecretWriter.

# Writing secrets

SecretWriter is the write end — store a secret by name, remove one — and it is
separate and optional. The service providers do not implement it, because a
service should rarely hold permission to write its own secrets. The provider
that does is secrets/keyring, for a CLI or desktop app that keeps a user's token
in the operating system's credential store and has to store it after a login and
remove it on logout. There is no combined interface: a caller that needs both
asks for both, and *keyring.SecretSource satisfies each.

# Caching, refreshing, and rotation

The providers that talk to a network are fetch-per-call, which pushes callers
toward resolving every secret at boot and holding the values for the life of the
process. That is the pattern that turns a key rotation into an outage: the
backend rotates, every running process keeps the old value until someone
redeploys, and nothing in the process can notice.

NewCachingSource is the decorator that removes the reason to do that. It gives
the source a TTL and read-through caching with single-flight, so a stampede of
cold readers costs one backend call; WithRefresh keeps entries warm in the
background so the round-trip leaves the hot path once the cache is warm; and
CachingSource.OnChange reports a value that changed, which is what lets a caller
re-derive whatever it built out of the old one — a signing keyring, a database
credential, an SDK client — without restarting.

An absent secret is cached too, briefly (WithNegativeTTL); each backend call has
a deadline of its own (WithFetchTimeout); and a name nobody has read for three
TTLs, and nobody has a hook on, is forgotten.

Rotation is observed by re-reading on a TTL, not by subscribing. The backends'
change-notification stories are divergent to absent, so polling is the portable
contract; OnChange does not preclude a push-capable provider later, since a push
is only a refresh that arrived early.

secrets/config wires all of this from configuration: set CacheTTL to wrap
whichever provider the config selected, and RefreshInterval to keep it warm.
*/
package secrets
