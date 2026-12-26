/*
Package jwt is the HS256 tokens.IssuerVerifier: JSON Web Tokens signed with a shared
secret.

# What HS256 commits you to

The signing key is symmetric. Verifying a token and minting one are the same
capability, so every service given the key to check tokens can also issue them —
if that is not what you want, the choice to make is a different algorithm, not a
different deployment topology. A key shorter than 32 bytes is refused at
construction, because HS256 will happily sign and verify under a short or
zero-length HMAC key and anyone who guesses it can forge a token.

A JWT's payload is base64, not ciphertext. Every claim is readable by anyone
holding the token, so extraClaims is for data a bearer may see: an account ID is
fine, an internal flag that reveals more than the holder should know is not. The
paseto sibling encrypts instead, and is the choice when the claims themselves are
sensitive.

# The kid header names the key

Every token names the key that signed it in its kid header, and parsing uses that
key and no other. A token with no kid, or one naming a key the Issuer does not
hold, is rejected with tokens.ErrUnknownKeyID. The header is signed, so rewriting
it to name another held key fails as a signature mismatch.

Tokens minted before this package wrote a kid carry none, so they are rejected
after an upgrade and their holders have to authenticate again.

See the tokens package for how to rotate a key.

# What parsing enforces

The parser accepts HMAC signing methods only, so a token presenting a different
alg — "none" included — is rejected before its signature is consulted rather than
verified under an algorithm the attacker chose. Beyond that it requires exp to be
present, and checks aud and iss against the values the Issuer was built with.

Minted tokens are backdated one minute in nbf, which buys that much clock skew
between the issuer and any verifier. IssueToken given a non-positive expiry uses
ten minutes rather than minting a token that never expires.

Claim-validation failures come back as the tokens package's sentinels, not
golang-jwt's, with the library's own error still wrapped underneath.
*/
package jwt
