package requestsigning

import (
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/cryptography/hashing"
	hmachasher "github.com/primandproper/primitives-go/v3/cryptography/hashing/hmac"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

// signingPayloadV1 renders the bytes a v1 signature actually covers:
//
//	v1.<unix timestamp>.<body>
//
// The scheme and the timestamp are inside the signed material rather than
// merely alongside it, and both are load-bearing.
//
// The timestamp is what makes a captured request expire. Signing the body alone
// produces a signature valid forever, so anyone who observes one request can
// replay it against the receiver indefinitely.
//
// The scheme prefix is what makes the construction replaceable. Without it, a
// v2 signature could be substituted by an attacker for a v1 signature over
// material that happens to coincide, and a receiver accepting both schemes
// during a migration would have no way to tell them apart. Binding the scheme
// into the signed bytes means a v1 signature can only ever verify as v1.
func signingPayloadV1(timestamp int64, body []byte) []byte {
	prefix := SchemeV1 + "." + strconv.FormatInt(timestamp, 10) + "."

	// Built in one allocation: this runs once per key per attempt, on bodies
	// that can be large.
	buf := make([]byte, 0, len(prefix)+len(body))
	buf = append(buf, prefix...)
	buf = append(buf, body...)

	return buf
}

// Sign renders the v1 SignatureHeader value for body at the given time, under
// every active key in keyring.
//
// It signs bytes, and knows nothing about the request that will carry them. A
// default Verifier therefore refuses what it returns; see SchemeV1.
//
// The result looks like:
//
//	v1,t=1753900000,s=<hex>,s=<hex>
//
// A second s= appears only during a rotation window, when keyring.Previous is
// set. Emitting both is what lets a receiver roll its key without coordinating
// an instant of downtime with whoever operates the sender: it accepts either
// signature while it switches, and the operator drops Previous once every
// receiver has.
//
// Verify accepts a header with any number of s= components, so widening this to
// a longer key list later is not a wire change.
func Sign(keyring Keyring, body []byte, at time.Time) (string, error) {
	if len(keyring.Current) == 0 {
		return "", ErrNoSigningKey
	}

	timestamp := at.UTC().Unix()

	return renderSignature(SchemeV1, keyring, timestamp, signingPayloadV1(timestamp, body)), nil
}

// renderSignature MACs payload under every key in keyring and renders the
// header. Both schemes share this format and differ in what payload holds.
func renderSignature(scheme string, keyring Keyring, timestamp int64, payload []byte) string {
	var sb strings.Builder

	sb.WriteString(scheme)
	sb.WriteString(",t=")
	sb.WriteString(strconv.FormatInt(timestamp, 10))

	for _, key := range keyring.Keys() {
		sb.WriteString(",s=")
		sb.WriteString(hashing.Hex(hmachasher.NewHMACSHA256Hasher(key), payload))
	}

	return sb.String()
}

// Verify checks a v1 SignatureHeader value against body under keyring, and is
// what a receiver holding bytes rather than a request calls on receipt. It
// accepts v1 only: a v2 signature covers a request, and there is none here to
// check it against.
//
// It ships with the signer on purpose. Verification is where these schemes are
// actually got wrong: receivers compare with ==, forget the timestamp check, or
// verify a re-serialized body rather than the received bytes. Handing out the
// sender and leaving the receiver to reimplement it from prose is how that
// keeps happening.
//
// body must be the exact bytes received, read before any decoding. Decoding and
// re-encoding changes key order and whitespace, and the signature covers bytes,
// not meaning.
//
// A signature verifies if it matches under any key in keyring, so a receiver
// holding both an old and a new key accepts requests from either side of a
// rotation.
func Verify(keyring Keyring, body []byte, signature string, opts ...Option) error {
	return verify(keyring, signature, newConfig(opts).Freshness, []string{SchemeV1},
		func(_ string, timestamp int64) ([]byte, error) { return signingPayloadV1(timestamp, body), nil })
}

// verify is what Verify and the Verifier object both run, so the two cannot
// drift on what a tolerance or a clock means.
//
// accepted is the schemes the caller will take. payload renders the material a
// scheme signs, and runs only for an accepted scheme with a fresh timestamp.
func verify(
	keyring Keyring,
	signature string,
	freshness Freshness,
	accepted []string,
	payload func(scheme string, timestamp int64) ([]byte, error),
) error {
	keys := keyring.Keys()
	if len(keys) == 0 {
		return ErrNoVerificationKey
	}

	scheme, timestamp, candidates, err := parseSignature(signature, accepted)
	if err != nil {
		return err
	}

	// Checked before any HMAC is computed; see Freshness.Check for why that
	// ordering is what keeps a replay flood cheap.
	if err = freshness.Check(time.Unix(timestamp, 0)); err != nil {
		return err
	}

	signed, err := payload(scheme, timestamp)
	if err != nil {
		return err
	}

	hashers := make([]hashing.Hasher, 0, len(keys))
	for _, key := range keys {
		hashers = append(hashers, hmachasher.NewHMACSHA256Hasher(key))
	}

	// Every key is tried against every candidate without short-circuiting; see
	// hmac.MatchesAny for why the loop does not break on a match.
	if !hmachasher.MatchesAny(hashers, signed, candidates...) {
		return ErrInvalidSignature
	}

	return nil
}

// maxSignatureComponents bounds how many components parseSignature will read,
// so an attacker cannot make a receiver allocate — or HMAC-compare against —
// an unbounded list by sending a header full of s= parts.
const maxSignatureComponents = 16

// parseSignature splits a SignatureHeader value into its scheme, timestamp, and
// candidate MACs.
//
// Unknown components are ignored rather than rejected, so a later scheme may add
// one without every existing receiver failing closed on it. A *scheme* that is
// not in accepted is rejected outright: it says what the signature covers, and
// ignoring it would mean verifying v2 material under v1 rules.
func parseSignature(signature string, accepted []string) (scheme string, timestamp int64, candidates [][]byte, err error) {
	parts := strings.Split(signature, ",")
	if len(parts) < 2 || len(parts) > maxSignatureComponents {
		return "", 0, nil, ErrInvalidSignature
	}

	scheme = strings.TrimSpace(parts[0])
	if !slices.Contains(accepted, scheme) {
		return "", 0, nil, platformerrors.Wrapf(ErrInvalidSignature, "unsupported signature scheme %q", scheme)
	}

	haveTimestamp := false

	for _, part := range parts[1:] {
		key, value, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found {
			return "", 0, nil, ErrInvalidSignature
		}

		switch key {
		case "t":
			if haveTimestamp {
				// Two timestamps means two readings of what was signed, and
				// picking either one is a guess.
				return "", 0, nil, ErrInvalidSignature
			}

			if timestamp, err = strconv.ParseInt(value, 10, 64); err != nil {
				return "", 0, nil, ErrInvalidSignature
			}

			haveTimestamp = true
		case "s":
			mac, decodeErr := hex.DecodeString(value)
			if decodeErr != nil {
				return "", 0, nil, ErrInvalidSignature
			}

			candidates = append(candidates, mac)
		}
	}

	if !haveTimestamp || len(candidates) == 0 {
		return "", 0, nil, ErrInvalidSignature
	}

	return scheme, timestamp, candidates, nil
}
