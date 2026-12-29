/*
Package jwt mints and verifies JSON Web Tokens, signed either with a shared secret
(HS256, Issuer) or with an Ed25519 private key (EdDSA, EdDSAIssuer and
EdDSAVerifier).

# Choosing between them

Choose EdDSA when some services check tokens and should not be able to mint them,
such as one auth service in front of many resource servers. The auth service holds
the private key in an EdDSAIssuer; the others each hold an EdDSAVerifier and the
public key, and a compromise of one of them does not let anyone issue tokens.

Choose HS256 when the service that mints tokens is the only one that checks them.
There is then nobody to keep the key from, and it is the faster of the two.

Neither hides anything. A JWT's payload is base64, not ciphertext. Every claim is
readable by anyone holding the token, with no key at all, so extraClaims is for
data a bearer may see: an account ID is fine, an internal flag that reveals more
than the holder should know is not. Of the forms this module ships only the paseto
sibling's v4.local encrypts, and it is the choice when the claims themselves are
sensitive.

# What HS256 commits you to

The signing key is symmetric. Verifying a token and minting one are the same
capability, so every service given the key to check tokens can also issue them. If
that is not what you want, use EdDSA. A key shorter than 32 bytes is refused at
construction, because HS256 will happily sign and verify under a short or
zero-length HMAC key and anyone who guesses it can forge a token.

# What EdDSA asks for

An EdDSAIssuer takes complete ed25519.PrivateKey values, and refuses one whose
stored public half is not the one its private half derives, since nothing signed
with it would verify. EdDSAVerifier takes the public halves under the same key IDs.

# The kid header names the key

Every token names the key that signed it in its kid header, and parsing uses that
key and no other. A token with no kid, or one naming a key that is not
held, is rejected with tokens.ErrUnknownKeyID. The header is signed, so rewriting
it to name another held key fails as a signature mismatch.

Tokens minted before this package wrote a kid carry none, so they are rejected
after an upgrade and their holders have to authenticate again.

See the tokens package for how to rotate a key.

# What parsing enforces

An Issuer accepts HMAC signing methods only, and the EdDSA types accept EdDSA only,
so a token presenting a different alg — "none" included — is rejected before its
signature is consulted rather than verified under an algorithm the attacker chose.
Accepting both families in one parser would let anyone mint: a public key is
public, and presented as an HMAC secret it would verify whatever was signed with
it.

A token parses only as it was minted. Changing any character of it fails, including
the last one of the signature, some of whose bits decode to nothing. So does adding
a line break anywhere, which base64 decoding would otherwise skip. Trim a token read
from a file or an environment variable before parsing it.

Beyond that, parsing requires exp to be present, and checks aud and iss against the
values the issuer or verifier was built with.

Minted tokens are backdated one minute in nbf, which buys that much clock skew
between the issuer and any verifier. IssueToken given a non-positive expiry uses
ten minutes rather than minting a token that never expires.

Claim-validation failures come back as the tokens package's sentinels, not
golang-jwt's, with the library's own error still wrapped underneath.
*/
package jwt
