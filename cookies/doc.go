/*
Package cookies encodes values into cookies that a browser can hold and this
service can later trust, and builds the *http.Cookie carrying them.

# What the cookie actually protects

A value is marshaled to JSON, stamped with the time it was issued, and encrypted
by the encryption.EncryptorDecryptor the manager was built with:

	cookie value    = base64url( Encrypt( plaintext, associated data ) )
	plaintext       = issued at (8 bytes, big-endian unix seconds) || JSON(value)
	associated data = "cookie:" || name

The encryption is authenticated, so the value is opaque to the client and a
tampered one fails to decode. Because the name is associated data, a cookie's
value does not decode under a different name.

That is confidentiality and integrity, not revocation. A cookie remains valid for
as long as its key is in the ring and its issue time is inside the configured
lifetime, so nothing here can withdraw one that has already been issued — a
session that must be revocable needs server-side state.

Config.Lifetime is required. It sets the cookie's MaxAge and Expires, which the
browser enforces, and it bounds the encrypted issue time, which Decode enforces:
a captured cookie replayed after Lifetime is ErrExpired.

Browsers silently drop cookies past roughly 4096 bytes, so a value that encodes to
more than that is ErrValueTooLong rather than a cookie that never arrives.

# Keys and rotation

The manager holds no key material and Config has no field for any. Keys belong to
the ring, ordinarily an encryption.Keyring built by encryptioncfg from material
that came out of secrets, or by cookiescfg.NewEncryptor from configuration.

In a do container the cookie ring is registered as an Encryptor, which is what
cookiescfg.RegisterCookieManager resolves. cookiescfg.RegisterEncryptor registers
the one a cookiescfg.EncryptorConfig describes, and an application that builds its
own registers it directly:

	do.ProvideValue[cookies.Encryptor](i, ring)

Being a type of its own is what keeps it apart from the
encryption.EncryptorDecryptor the rest of the container encrypts with, so cookie
keys can be rotated on the schedule below without regard to anything stored under
the other ring.

Every cookie names the key that encrypted it, so rotating is not a mass sign-out:

 1. Add the new key to the ring on every instance, leaving the old one current,
    so that every instance can read what any of them is about to write.
 2. Name the new key current. New cookies use it; outstanding ones still decode
    under the old key.
 3. Once Lifetime has elapsed since the last instance stopped writing under the
    old key, every cookie it encrypted has expired. Remove it.

With an EncryptorConfig each step is a change to configuration alone: the first and
last edit its keys, and the second its current key ID.

Removing a key sooner fails every cookie still encrypted under it, which is also
how to invalidate them on purpose when a key leaks.

A deployment that wants one ring for both registers the same one under both
types. Lifetime then no longer says when an old key can go: it has to stay for as
long as anything else encrypted under it still needs to be read.

# Errors

Decode reports encryption.ErrAuthenticationFailed for a cookie that was tampered
with, was encrypted under a key the ring does not hold, or was issued under
another name, and does not say which: distinguishing them for a caller
distinguishes them for an attacker. The cause is logged and traced. A value that
is not base64url, or is too short to hold an issue time, is ErrMalformed.

# The attributes are not optional

BuildCookie always sets HttpOnly and Path=/, and takes Secure, Domain, SameSite,
and the expiry from config. SameSite defaults to Lax, and configuring None is
rejected unless SecureOnly is also set, because browsers silently drop a
SameSite=None cookie that is not Secure — a validation error at startup is the
only place that failure is visible.

# Upgrading from v2

Every outstanding v2 cookie fails to decode, so each browser session is asked to
sign in once. v2 cookies were written by gorilla/securecookie in a different
format, and there is no transitional reader. Treat a Decode error as the absence
of a cookie, not as a server error, and the upgrade needs nothing further.

NewCookieManager is now NewManager and takes the encryptor as its second argument,
and SecureCookieManager is CookieManager. Config.Base64EncodedHashKey and
Config.Base64EncodedBlockKey are gone, with their HASH_KEY and BLOCK_KEY
environment variables, and Config.Lifetime must be set. Values are JSON rather
than gob, so unexported and json:"-" fields do not survive, and a value decoded
into an any comes back as JSON's types.
*/
package cookies
