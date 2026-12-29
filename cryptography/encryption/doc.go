/*
Package encryption provides authenticated encryption over a rotatable set of
keys.

The surface is three interfaces and one implementation. Cipher is
single-key authenticated encryption, and it is what a provider implements —
see the aes and xchacha subpackages. Keyring composes Ciphers into an EncryptorDecryptor
that writes under a current key and reads under any key it still holds.
KeyWrapper is a separate seam for encrypting key material rather than data;
see the kms subpackage.

# Choosing a cipher

Both ciphers use a 32-byte key and a fresh random nonce per message. What
separates them is how many messages one key can safely seal.

AES-256-GCM (aes) suits hardware with AES instructions, and deployments that need
a FIPS-approved algorithm. Its nonce is 96 bits, so one key may seal at most 2^32
messages, about 4.3 billion, counted across every process using that key. Beyond
that, a repeated nonce is no longer a negligible risk, and a repeat exposes the
XOR of two plaintexts and lets an attacker forge messages. The keyring counts
encryptions per key ID, which is the number to watch; rotate well before the
limit.

XChaCha20-Poly1305 (xchacha) suits a key that may seal a very large number of
values, such as a long-lived key for row-level encryption. Its nonce is 192 bits,
so a random repeat is negligible at any realistic volume. It is not
FIPS-approved.

# Rotation

A ciphertext names the key that produced it, in the clear, at the front of the
frame. That one fact is what makes rotation incremental: adding a key and
naming it current changes what new writes use, and every existing ciphertext
keeps opening under the key it already names. Nothing has to be re-encrypted
at the moment of the change.

Moving old rows over is therefore a background concern rather than a flag day —
re-encrypt on next write, and sweep whatever is never written again. The
keyring counts decryptions per key ID so that sweep has a finish line:
decryptions still attributed to a retired key are exactly the rows that have
not been reached.

A ciphertext naming a key the ring does not hold is counted too, but without its
key ID: that ID is read before anything is authenticated, so a label made from
it would be chosen by whoever sent the ciphertext. The span and the returned
error carry it, escaped.

The dangerous operation is retiring a key, not adding one. A key dropped from
the ring while ciphertexts still name it makes those rows unreadable, and
permanently so once the material is gone.

Rotation is also how a deployment changes algorithm, because each key in a ring
has its own Cipher. With the config subpackage, moving from AES-256-GCM to
XChaCha20-Poly1305 goes:

 1. Add a new key to the keyset, and name its algorithm in KeyProviders. Leave
    Provider alone, since it still says how the existing keys are read. Deploy
    this everywhere, so every reader holds the new key before anything is
    written under it.
 2. Make the new key current, by setting CurrentKeyID.
 3. Sweep: re-encrypt what still names the old key.
 4. Retire the old key once nothing names it.

Never change the algorithm of a key that has already encrypted something. Its
ciphertexts name only the key, so they would all stop opening.

# Associated data

Encrypt and Decrypt take associated data alongside the payload: authenticated,
not encrypted, and not recoverable from the ciphertext. Supplying the identity
of the thing being encrypted — a row's primary key, a subject ID, a column
name — binds the ciphertext to where it lives, so a value lifted out of one row
and pasted into another fails to open instead of quietly decrypting. Passing
nil is allowed and means no binding.

The frame header is authenticated too. Without that, rewriting the key ID on a
stored ciphertext would steer decryption at a different key, and the only thing
standing in the way would be that the wrong key happens to fail.

# Errors

Everything that fails to authenticate reports ErrAuthenticationFailed, whether
the cause was tampering, the wrong key, or associated data that does not match.
That is deliberate: distinguishing them for a caller distinguishes them for an
attacker. Bytes that cannot be parsed at all are ErrMalformedCiphertext, which
is a different problem — not a ciphertext this package produced — and a
ciphertext naming a key the ring does not hold is ErrUnknownKeyID, which is
usually an operational problem worth alerting on rather than a security event.
*/
package encryption
