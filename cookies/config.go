package cookies

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// SameSite policy values accepted by Config.SameSite (case-insensitive). An
// empty value defaults to Lax.
const (
	SameSiteLax    = "lax"
	SameSiteStrict = "strict"
	SameSiteNone   = "none"
)

// Config configures a CookieManager. It holds no key material: the keys belong to
// the encryption.EncryptorDecryptor NewManager is given.
type Config struct {
	Domain   string `env:"DOMAIN"    json:"domain,omitempty"   yaml:"domain,omitempty"`
	SameSite string `env:"SAME_SITE" json:"sameSite,omitempty" yaml:"sameSite,omitempty"`
	// Lifetime is how long an issued cookie decodes, and its MaxAge and Expires.
	// It is required, and at least five minutes.
	Lifetime   config.Duration `env:"LIFETIME"    json:"lifetime,omitempty"   yaml:"lifetime,omitempty"`
	SecureOnly bool            `env:"SECURE_ONLY" json:"secureOnly,omitempty" yaml:"secureOnly,omitempty"`
}

const minCookieLifetime = 5 * time.Minute

func (c *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, c,
		validation.Field(&c.Lifetime, validation.Required, validation.Min(minCookieLifetime)),
		validation.Field(&c.SameSite, validation.By(c.validateSameSite)),
	)
}

// validateSameSite accepts an empty value (defaults to Lax) or any of the
// SameSite constants case-insensitively, and rejects SameSite=None unless
// SecureOnly is set.
func (c *Config) validateSameSite(any) error {
	switch strings.ToLower(c.SameSite) {
	case "", SameSiteLax, SameSiteStrict:
		return nil
	case SameSiteNone:
		if !c.SecureOnly {
			// Browsers silently drop a SameSite=None cookie that is not Secure.
			return fmt.Errorf("cookie SameSite=%s requires SecureOnly", SameSiteNone)
		}
		return nil
	default:
		return fmt.Errorf("unsupported cookie SameSite value %q", c.SameSite)
	}
}
