/*
Package requestsigning proves that an HTTP request was produced by someone
holding a shared key, that it was produced recently, and that it was meant for
the method, host, path and query it arrived at.

It is one implementation of the timestamped-HMAC scheme, for every place the
platform needs one: outbound webhooks, inbound webhooks from a third party, and
first-party service-to-service calls. Those three used to be three
reimplementations, and the failure mode of a reimplemented signing scheme is
that it looks fine until somebody times a comparison.

	X-Platform-Signature: v2,t=1753900000,s=<hex(HMAC-SHA256(key, signed material))>
	X-Platform-Timestamp: 1753900000

# The signed material

v2 is what NewSigner and NewVerifier use. It signs these seven fields, joined by
a single newline (0x0A), with none after the last:

	v2
	<unix timestamp, decimal>
	<METHOD, upper case>
	<host, lower case, port omitted when it is the scheme's default>
	<escaped path, exactly as sent; "/" when empty>
	<raw query, exactly as sent, without "?"; empty line when none>
	<lower-case hex SHA-256 of the body; of the empty string when there is no body>

So a POST of {"id":1} to https://API.example.com:443/accounts/1/credit?amount=5
signs

	v2
	1753900000
	POST
	api.example.com
	/accounts/1/credit
	amount=5
	037c9214eef74cc3887f3a4f085b4e17d76280dafd273b0ee160c09c4ba1cfd4

The host is the Host header's value, which net/http has already converted to
punycode and stripped of any IPv6 zone. The path and query are the bytes on the
request line: they are not decoded, re-encoded, cleaned or reordered, so
something between the two ends that rewrites either one breaks the signature. A
"?" with nothing after it is the same as no query. No field can contain a
newline, so no two requests share a rendering.

v1 is the older scheme, and signs only

	v1.<unix timestamp, decimal>.<body>

It says nothing about where the request is going, so a captured v1 signature is
good for any method, host, path and query with the same body, and one captured
bodyless GET is good for every GET. That is acceptable for a webhook, whose
receiver is one known endpoint, and WithScheme(SchemeV1) selects it there. It is
also what the Sign and Verify functions speak, because they are given bytes and
not a request.

# The host

A Host header is written by whoever sends the request. A verifier that has not
been told its own name checks the signature against whatever that header says, so
a request captured on its way to one service verifies at another that shares the
key, if it is replayed there with its Host unchanged. WithPublicHosts closes
that: the verifier refuses any host it was not given.

	verifier, err := requestsigning.NewVerifier(keys,
		requestsigning.WithPublicHosts("api.example.com"))

It is also what a verifier behind a proxy needs. The proxy must pass the Host
header through, and the option names the host clients use, not the upstream one.

# Moving from v1 to v2

The two never verify as each other, so the verifiers go first. Give them
WithScheme(SchemeV2, SchemeV1), upgrade the signers, then remove the option. A
verifier that accepts both is only as strong as v1 until then.

# Version, timestamp, rotation

Both the version and the timestamp are inside the signed material, and each is
load-bearing.

The timestamp is what makes a captured request expire. A signature without one
is valid forever, so anyone who observes one request can replay it
indefinitely. Verification rejects anything outside DefaultTolerance, and does so
before computing any HMAC, so a replay flood costs the receiver nothing.

The version is what makes the construction replaceable. Binding the scheme into
the signed bytes means a v1 signature can only ever verify as v1, which is how
v2 could be introduced alongside it rather than by flag-day.

Rotation is the other half. Keyring carries Current and Previous, and a request
is signed under both while Previous is set — several s= components in one
header. Either side rolls its key by accepting both for as long as it needs, and
the operator clears Previous afterwards. A single shared secret cannot be rolled
at all without breaking every counterparty simultaneously; in practice that
means it never gets rolled.

# The three seams

Sign and Verify are the functions, for code that already holds the bytes, and
they speak v1 — webhooks signs its deliveries through Sign.

Signer and Verifier are the interfaces, for code that should not have to. Both
resolve their keyring per operation through a KeySource, which is what turns a
rotation into a change in the secret store rather than a deploy.

Both take an *http.Request, and that is load-bearing rather than convenient. The
signer reads its bytes out of the same request its caller is about to send, so
signing one payload and transmitting another is not a mistake the shape can
make; the verifier locates its own proof, so which header carries it stays the
scheme's business instead of something every wiring site restates. Both read the
body through RequestBody, which prefers GetBody — the callers in this module set
it, so the read rewinds rather than consumes and the handler downstream still
gets every byte.

What the interfaces do not decide is how much of a body is worth reading. That
bound is a serving concern and it lives in requestsigning/http, which caps the
read before the verifier ever sees the request.

	keys, err := requestsigning.NewSecretKeySource(secretSource, "SIGNING_KEY", "SIGNING_KEY_PREVIOUS")
	if err != nil {
		return err
	}

	signer, err := requestsigning.NewSigner(keys)
	if err != nil {
		return err
	}

	client, err := httpclient.NewHTTPClient(
		httpclient.WithRequestSigning(signer),
		httpclient.WithRetryPolicy(policy),
	)

The signing transport sits *under* the retry loop, so every attempt is signed
afresh. A retry that fires after thirty seconds of backoff carrying the original
attempt's timestamp arrives stale, and the receiver is right to reject it — which
is a failure that only shows up under load, in the requests that were already
having a bad time.

The inbound half is a routing.Middleware in requestsigning/http, over the same
Verifier.

# Keys

Read them through secrets, not config. NewSecretKeySource resolves both names on
every operation, which is affordable because secrets.NewCachingSource answers
from memory and consults the backend once per TTL; pair it with
secrets.WithRefresh so a rotation is noticed on a timer rather than on the next
request.

The secret's value is used as key material verbatim. A store holding it base64-
or hex-encoded should be wrapped in a KeySourceFunc that decodes it, so what the
store holds and what the HMAC consumes cannot drift.

# Other schemes

v1 and v2 are what this package mints, and not the only things it can check.
Verifier is an interface so that an inbound scheme somebody else designed is an
implementation of it rather than a second verification stack — the receiving
service runs one middleware over one seam either way. An implementation owes two
things: a Scheme name for its spans and log lines, and a VerifyRequest that
finds its own proof on the request and checks it, with the body read through
RequestBody so that what it verifies and what the handler sees are the same
bytes.

Code that holds bytes rather than a request — a queue consumer reading a
message payload, a test — wants the Verify function instead. The interface is
deliberately HTTP-shaped; the function is not.

There is no registry of schemes by name, and that is deliberate. Which scheme
guards an endpoint is something the wiring already knows — it is choosing the
route and the key source in the same breath — so a name-to-constructor map would
buy nothing except package-level mutable state and an ordering dependency
between init functions. A service that genuinely needs to pick from a config
string does what the rest of this module does: a config subpackage with a switch
over the providers it imports, returning errors.ErrUnknownProvider for a name it
does not carry.

Whatever the selection mechanism, it belongs to startup. Reading the scheme off
an incoming request would let the caller choose which verifier judges it, and a
caller who can choose picks the weakest one on offer. That is what a verifier
given both v1 and v2 permits, which is why it is for a migration and nothing
longer.

# What the failures mean

ErrInvalidSignature is deliberately undifferentiated — missing header, malformed
header, a scheme this verifier does not accept, wrong key, tampered request, a
host that is not this verifier's are one error, because telling a caller which
one applied tells an attacker how close a forgery came. ErrStaleSignature is
separate, because clock skew is the one benign cause and an operator can act on
it. Both map to 401 through errors/http, and to codes.Unauthenticated through
errors/grpc.

ErrNoVerificationKey is neither: a verifier holding no keys rejects everything,
which looks identical to a fleet of callers that all got their signing wrong.
It is unmapped, so it surfaces as a 500 — the server's fault, reported as the
server's fault.
*/
package requestsigning
