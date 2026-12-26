/*
Package tokens is the seam for bearer tokens: an Issuer mints them and a Verifier
parses them back. The jwt and paseto subpackages implement both.

The two are separate so that a service which only checks tokens can be handed
something that cannot mint them. With the symmetric algorithms implemented today
that limits the code and not the key: whoever holds the key can still mint.

# The issuer owns the registered claims

IssueToken sets iss, sub, aud, exp, nbf, iat, and jti itself, and rejects any of
those names in extraClaims with ErrReservedClaim rather than letting a caller
overwrite one. A caller that could set its own exp could mint an immortal token
through the same code path that mints ordinary ones, and the check is what keeps
the token's lifetime a property of the issuer rather than of whoever called it.

Application claims travel in extraClaims and come back through Claims.Get and
Claims.GetString. The typed accessors cover only the claims the issuer owns.

# Parse failures are provider-independent

A token that decodes and authenticates but fails claim validation reports one of
this package's sentinels — ErrTokenExpired, ErrTokenNotYetValid,
ErrInvalidAudience, ErrInvalidIssuer — whichever backend produced it. That is
what makes swapping JWT for PASETO a configuration change: a refresh flow
branching on ErrTokenExpired keeps matching, where it would otherwise silently
stop the moment the underlying library's own sentinel changed.

Which failure comes first is the backend's own. A token minted for another
audience or by another issuer never authenticates under the paseto issuer, which
binds both into the encryption, so it is a parse error there and one of the
sentinels under jwt. Both reject it.

Implementations translate rather than replace, so the backing library's error is
still reachable underneath for anyone who wants the detail.

# Rotation

An issuer holds a Keyset and the ID of the current key in it. Tokens are minted
under the current key and name it in the clear; parsing looks up the key a token
names. To replace a key:

 1. Add the new key to the keyset, leaving the old one current, everywhere tokens
    are verified. An instance that does not hold the new key yet rejects tokens
    minted under it, so in a rolling deploy this step finishes before the next
    one starts.
 2. Name the new key current. Outstanding tokens keep parsing under the key they
    name.
 3. Wait out the longest lifetime any token was issued with, counted from when the
    last instance stopped minting under the old key.
 4. Remove the old key from the keyset.

Retiring a key rejects every token that names it, with ErrUnknownKeyID, whether or
not the token has expired. No other key is tried. Skipping step 3 therefore signs
out whoever still holds one, which is also what to do on purpose when a key has
leaked.

Parses are counted per key, under the attribute token.key.id, as
jwt_issuer_parse_requests and paseto_issuer_parse_requests, with failures in the
matching _errors counter. A token's key ID is read before the token is
authenticated, so requests alone includes forgeries that name the old key and
expired tokens. Requests minus errors under the old key counts the good tokens
still arriving under it, and has stopped rising when the key can be retired. A
parse that names no held key is counted without the attribute, since the name is
whatever the sender chose.

# The noop issuer authenticates everything

NoopIssuer mints the empty string and, more importantly, parses anything at all
into empty claims with a nil error. It is a stand-in for a service that issues no
tokens, not a degraded issuer: reaching it from a code path that treats a
successful parse as proof of identity turns every request into an authenticated
one with an empty subject. It has to be named explicitly to be built, and that is
the only thing standing between a misconfiguration and that outcome.
*/
package tokens
