/*
Package aes provides the AES-256-GCM encryption.Cipher.

Every message is sealed under a fresh random 96-bit nonce, which limits how much
one key may safely be used: NIST SP 800-38D allows at most 2^32 encryptions,
about 4.3 billion, under a single key. The limit counts every message sealed
under the key by every process holding it, not messages per process. Past it, the
chance of a repeated nonce stops being negligible, and a repeat exposes the XOR
of the two plaintexts and lets an attacker forge messages under that key.

Rotate to a new key well before the limit, or use the xchacha package where one
key may seal a very large number of values.
*/
package aes
