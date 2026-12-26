/*
Package paseto is the PASETO v4.local tokens.Issuer: tokens whose claims are
encrypted rather than merely signed.

# What v4.local commits you to

The token is encrypted with XChaCha20 and authenticated with keyed BLAKE2b, both
under keys derived from one symmetric key, so the claims are opaque to whoever
holds the token — the difference from the jwt sibling, whose payload is base64
and readable by anyone. That makes this the choice when a claim is something the
bearer should not be able to read.

Symmetric still means one capability: any holder of the key can mint as well as
verify, exactly as with HS256.

The key must be 32 bytes, and NewSigner checks that rather than merely checking
for an empty one: an empty key is reported as errors.ErrEmptyInputParameter and
any other wrong length as errors.ErrUnrecognizedInputValue, both naming the
length and never the key.

# A token is bound to its issuer and audience

v4 authenticates an implicit assertion: data that both sides must supply and the
token does not carry. Here it is the issuer and audience the Signer was built
with, each prefixed with its length in bytes ("6:issuer8:audience"). A token
minted for one audience therefore does not authenticate under a Signer built for
another, even one holding the same key, and is refused before any claim in it is
read.

That refusal is a parse error, like a wrong key or an altered token, and not
tokens.ErrInvalidAudience or tokens.ErrInvalidIssuer: nothing in a token that
fails authentication can be trusted to say why. Those two sentinels are for a
token that does authenticate and carries the wrong claims, which takes a minter
that holds the key and is not this package.

The footer is unencrypted, and tokens are minted without one.

# Claim validation is this package's job, not the library's

Parsing is authenticated decryption and nothing more: it proves the token was
sealed under this key for this issuer and audience and has not been altered, and
says nothing about whether it has expired. So exp, nbf, aud, and iss are checked
here explicitly, and a token with no exp at all is rejected as expired rather
than treated as eternal.

Minted tokens are backdated one minute in nbf for clock skew, and a non-positive
expiry becomes ten minutes. Both match the jwt sibling, which is what lets a
deployment swap one for the other.

# Upgrading from v2

Before v3 of this module, this package minted v2.local tokens, a protocol version
the PASETO specification has since deprecated. A Signer no longer parses them: a
v2.local token fails with a parse error like any other malformed input, and there
is no option to accept both.

The key does not change, being 32 bytes in either version, and nor does the
configuration. Tokens outstanding at the moment of the upgrade stop working, so
their holders have to authenticate again. At the default ten-minute lifetime that
is brief; a deployment holding long-lived tokens has to re-issue them. During a
rolling deploy, instances on either side of the upgrade reject each other's
tokens.
*/
package paseto
