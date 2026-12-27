package cookies

import (
	"net/http"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test/must"
)

// A session cookie is encoded once per login and decoded on every authenticated
// request thereafter, so Decode is the row that matters and Encode is the one it
// is worth comparing against.
//
// The key ring does most of the work, and JSON the rest. The numbers are here so
// that the cost of carrying session state in a cookie is a measured quantity
// rather than an assumption, and so the o11y wrapper this package adds around it
// can be seen for what it is next to that.

// benchSessionValue is the shape a real session cookie carries, rather than a
// bare string: whatever it is given is marshaled to JSON, so the value's
// complexity is part of the cost.
type benchSessionValue struct {
	CreatedAt time.Time
	UserID    string
	AccountID string
	Scopes    []string
}

func benchManager(b *testing.B) Manager {
	b.Helper()

	m, err := NewManager(&Config{
		Domain:     "example.com",
		SameSite:   SameSiteLax,
		Lifetime:   config.Duration(time.Hour),
		SecureOnly: true,
	}, ringForTest(b, "k1", "k1"))
	must.NoError(b, err)

	return m
}

func benchValue() *benchSessionValue {
	return &benchSessionValue{
		UserID:    "user_01HZY3K4M5N6P7Q8R9S0T1U2V3",
		AccountID: "acct_01HZY3K4M5N6P7Q8R9S0T1U2V3",
		CreatedAt: time.Date(2026, time.August, 3, 12, 30, 45, 0, time.UTC),
		Scopes:    []string{"read", "write"},
	}
}

func BenchmarkManager(b *testing.B) {
	m := benchManager(b)
	ctx := b.Context()
	value := benchValue()

	encoded, err := m.Encode(ctx, "session", value)
	must.NoError(b, err)

	b.Run("Encode", func(b *testing.B) {
		for b.Loop() {
			stringSink, _ = m.Encode(ctx, "session", value)
		}
	})

	// The per-request row: every authenticated request decodes one of these.
	b.Run("Decode", func(b *testing.B) {
		for b.Loop() {
			var out benchSessionValue
			_ = m.Decode(ctx, "session", encoded, &out)
		}
	})

	// A tampered or expired cookie takes the refusal path, which has to stay
	// cheap: an attacker chooses how often it runs.
	b.Run("Decode/rejected", func(b *testing.B) {
		tampered := encoded[:len(encoded)-4] + "AAAA"

		for b.Loop() {
			var out benchSessionValue
			_ = m.Decode(ctx, "session", tampered, &out)
		}
	})

	// BuildCookie is Encode plus the http.Cookie the caller would otherwise
	// assemble themselves, so the delta is what the convenience costs.
	b.Run("BuildCookie", func(b *testing.B) {
		for b.Loop() {
			cookieSink, _ = m.BuildCookie(ctx, "session", value)
		}
	})
}

var (
	stringSink string
	cookieSink *http.Cookie
)
