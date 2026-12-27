/*
Package paseto mints and verifies PASETO v4 tokens, either encrypted under a shared
key (v4.local, Issuer) or signed with an Ed25519 private key (v4.public,
PublicIssuer and PublicVerifier).

# Choosing between them

Choose v4.public when some services check tokens and should not be able to mint
them, such as one auth service in front of many resource servers. The auth service
holds the private key in a PublicIssuer; the others each hold a PublicVerifier and
the public key, and a compromise of one of them does not let anyone issue tokens.

Choose v4.local when a claim is something the bearer should not be able to read, or
when the service that mints tokens is the only one that checks them.

The two do not combine. A v4.public payload is signed and not encrypted: it is
base64, readable by anyone holding the token with no key at all, exactly like a
JWT's. Only v4.local hides claims.

Each type accepts its own form and no other, so a v4.local token is rejected by
PublicVerifier whatever it was encrypted under, and a v4.public one by Issuer.

# What v4.local commits you to

The token is encrypted with XChaCha20 and authenticated with keyed BLAKE2b, both
under keys derived from one symmetric key, so the claims are opaque to whoever
holds the token.

Symmetric still means one capability: any holder of the key can mint as well as
verify, exactly as with HS256.

Every key must be 32 bytes, and NewIssuer checks that rather than merely checking
for an empty one: an empty key is reported as errors.ErrEmptyInputParameter and
any other wrong length as errors.ErrUnrecognizedInputValue, both naming the
length and never the key.

# What v4.public asks for

A PublicIssuer takes complete ed25519.PrivateKey values, and refuses one whose
stored public half is not the one its private half derives, since nothing signed
with it would verify. PublicVerifier takes the public halves under the same key IDs.

# A token is bound to its issuer and audience

v4 authenticates an implicit assertion: data that both sides must supply and the
token does not carry. Here it is the issuer and audience given to the
constructor, each prefixed with its length in bytes ("6:issuer8:audience"). A token
minted for one audience therefore does not authenticate under an issuer or verifier
built for another, even one holding the same key, and is refused before any claim
in it is read.

That refusal is a parse error, like a wrong key or an altered token, and not
tokens.ErrInvalidAudience or tokens.ErrInvalidIssuer: nothing in a token that
fails authentication can be trusted to say why. Those two sentinels are for a
token that does authenticate and carries the wrong claims, which takes a minter
that holds the key and is not this package.

# The footer names the key

A token's footer is the ID of the key it is encrypted under or signed with, as bare
text and not JSON. It is not encrypted, so anyone holding the token can read it.

Parsing reads the footer before the token is authenticated, uses it to choose a
key and for nothing else, and then authenticates the whole token under that key,
footer included. Rewriting the footer to name another held key therefore fails
authentication. A token with no footer, or one naming a key that is not
held, is rejected with tokens.ErrUnknownKeyID, and no other key is tried.

See the tokens package for how to rotate a key.

# Claim validation is this package's job, not the library's

The library's parsing authenticates and nothing more: it proves the token was sealed
or signed under this key for this issuer and audience and has not been altered, and
says nothing about whether it has expired. So exp, nbf, aud, and iss are checked
here explicitly, and a token with no exp at all is rejected as expired rather
than treated as eternal.

Minted tokens are backdated one minute in nbf for clock skew, and a non-positive
expiry becomes ten minutes. Both match the jwt sibling, which is what lets a
deployment swap one for the other.

# Upgrading from v2

Before v3 of this module, this package minted v2.local tokens, a protocol version
the PASETO specification has since deprecated. An Issuer no longer parses them: a
v2.local token fails with a parse error like any other malformed input, and there
is no option to accept both.

The key material does not change, being 32 bytes in either version, but it now
needs an ID and is supplied as a tokens.Keyset. Tokens outstanding at the moment
of the upgrade stop working, so their holders have to authenticate again. At the default ten-minute lifetime that
is brief; a deployment holding long-lived tokens has to re-issue them. During a
rolling deploy, instances on either side of the upgrade reject each other's
tokens.
*/
package paseto
