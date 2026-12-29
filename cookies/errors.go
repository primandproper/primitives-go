package cookies

import (
	"github.com/primandproper/primitives-go/v3/errors"
)

var (
	// ErrExpired is returned by Decode for an authentic cookie issued longer ago
	// than Config.Lifetime. The issue time is inside the ciphertext, so a client
	// that keeps a cookie past its MaxAge cannot extend it.
	ErrExpired = errors.New("cookie has expired")

	// ErrMalformed is returned by Decode for a value that is not base64url, or
	// that is too short to hold the time it was issued. It means the value is not
	// a cookie this package produced; one that is merely not authentic reports
	// encryption.ErrAuthenticationFailed.
	ErrMalformed = errors.New("malformed cookie")

	// ErrValueTooLong is returned by Encode and BuildCookie when the encoded
	// value exceeds 4096 bytes. Browsers silently drop cookies past roughly that
	// size, so this is the only place the failure is visible.
	ErrValueTooLong = errors.New("encoded cookie value is too long")
)
