/*
Package xchacha provides the XChaCha20-Poly1305 encryption.Cipher.

Every message is sealed under a fresh random 192-bit nonce. A nonce that long
makes a random repeat negligible for any realistic number of messages, so
unlike the AES-256-GCM cipher in the aes package, one key can seal as many
values as a deployment will ever write.

It is not a FIPS-approved algorithm. Where that matters, use aes and rotate keys
before its per-key message limit.
*/
package xchacha
