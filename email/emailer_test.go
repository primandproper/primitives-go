package email

import (
	"net/mail"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestFormatAddress(T *testing.T) {
	T.Parallel()

	T.Run("bare address when there is no name", func(t *testing.T) {
		t.Parallel()

		for _, name := range []string{"", "   "} {
			got, err := FormatAddress(name, "a@example.com")
			must.NoError(t, err)
			test.EqOp(t, "a@example.com", got)
		}
	})

	// The reason this is a function rather than a Sprintf. Several providers
	// accept a comma-separated list wherever they accept an address, so an
	// unescaped comma in a display name adds recipients.
	T.Run("quotes a display name containing a comma", func(t *testing.T) {
		t.Parallel()

		got, err := FormatAddress(`Spot, attacker@evil.example`, "a@example.com")
		must.NoError(t, err)

		test.StrContains(t, got, `"Spot, attacker@evil.example"`)
		test.StrHasSuffix(t, "<a@example.com>", got)
	})

	T.Run("escapes quotes in a display name", func(t *testing.T) {
		t.Parallel()

		got, err := FormatAddress(`Spot "the" Dog`, "a@example.com")
		must.NoError(t, err)

		test.StrContains(t, got, `\"the\"`)
	})

	// The property, checked rather than asserted about the rendering: whatever a
	// hostile name contains, the result parses as exactly one mailbox and that
	// mailbox is the address the caller named.
	T.Run("a hostile name still yields one recipient", func(t *testing.T) {
		t.Parallel()

		got, err := FormatAddress(`x <a@attacker.example>,`, "real@example.com")
		must.NoError(t, err)

		parsed, err := mail.ParseAddress(got)
		must.NoError(t, err)
		test.EqOp(t, "real@example.com", parsed.Address)

		list, err := mail.ParseAddressList(got)
		must.NoError(t, err)
		test.SliceLen(t, 1, list)
	})

	T.Run("rejects anything but a single bare address", func(t *testing.T) {
		t.Parallel()

		for _, address := range notBareAddresses {
			for _, name := range []string{"", "Spot"} {
				got, err := FormatAddress(name, address)
				test.ErrorIs(t, err, ErrInvalidMessage, test.Sprintf("name %q, address %q", name, address))
				test.EqOp(t, "", got)
			}
		}
	})
}

// notBareAddresses are values that are not one address and nothing else, most of
// which net/mail parses happily.
var notBareAddresses = []string{
	"",
	"   ",
	"not an address",
	"a@example.com, b@example.com",
	"a@example.com,",
	"a@example.com\r\nBcc: b@example.com",
	"a@example.com\n",
	" a@example.com",
	"Name <a@example.com>",
	"<a@example.com>",
	"a@example.com (comment)",
	"group: a@example.com;",
	`"a, b"@example.com`,
	"a@[x,b@example.com]",
}

func TestOutboundEmailMessage_ReplyTo(T *testing.T) {
	T.Parallel()

	T.Run("names none", func(t *testing.T) {
		t.Parallel()

		for _, m := range []*OutboundEmailMessage{
			nil,
			{ReplyToName: "Ignored without an address"},
			{ReplyToAddress: " \t\r\n"},
		} {
			test.False(t, m.HasReplyTo())

			got, err := m.ReplyTo()
			must.NoError(t, err)
			test.EqOp(t, "", got)
		}
	})

	T.Run("a bare address", func(t *testing.T) {
		t.Parallel()

		m := &OutboundEmailMessage{ReplyToAddress: "owner@example.com"}
		test.True(t, m.HasReplyTo())

		got, err := m.ReplyTo()
		must.NoError(t, err)
		test.EqOp(t, "owner@example.com", got)
	})

	T.Run("a display name is quoted", func(t *testing.T) {
		t.Parallel()

		got, err := (&OutboundEmailMessage{ReplyToAddress: "owner@example.com", ReplyToName: "Owner, Studio"}).ReplyTo()
		must.NoError(t, err)
		test.EqOp(t, `"Owner, Studio" <owner@example.com>`, got)
	})

	T.Run("rejects a list", func(t *testing.T) {
		t.Parallel()

		_, err := (&OutboundEmailMessage{ReplyToAddress: "a@example.com, b@example.com"}).ReplyTo()
		test.ErrorIs(t, err, ErrInvalidMessage)
	})
}

func TestOutboundEmailMessage_Validate(T *testing.T) {
	T.Parallel()

	valid := func() *OutboundEmailMessage {
		return &OutboundEmailMessage{
			ToAddress:      "recipient@example.com",
			ToName:         "Recipient, Name",
			FromAddress:    "sender@example.com",
			FromName:       "Sender Name",
			ReplyToAddress: "owner@example.com",
			ReplyToName:    "Owner Name",
			Subject:        "the subject line",
			HTMLContent:    "<p>the\r\nhtml body</p>",
		}
	}

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		must.NoError(t, valid().Validate())
	})

	T.Run("names and reply-to are optional", func(t *testing.T) {
		t.Parallel()

		m := valid()
		m.ToName, m.FromName, m.ReplyToName, m.ReplyToAddress = "", "", "", "  "
		must.NoError(t, m.Validate())
	})

	T.Run("nil message", func(t *testing.T) {
		t.Parallel()

		must.ErrorIs(t, (*OutboundEmailMessage)(nil).Validate(), ErrInvalidMessage)
	})

	T.Run("malformed addresses", func(t *testing.T) {
		t.Parallel()

		for name, field := range map[string]func(*OutboundEmailMessage) *string{
			"to address":       func(m *OutboundEmailMessage) *string { return &m.ToAddress },
			"from address":     func(m *OutboundEmailMessage) *string { return &m.FromAddress },
			"reply-to address": func(m *OutboundEmailMessage) *string { return &m.ReplyToAddress },
		} {
			for _, address := range notBareAddresses {
				m := valid()
				*field(m) = address

				// A blank reply-to is no reply-to.
				if name == "reply-to address" && !m.HasReplyTo() {
					continue
				}

				err := m.Validate()
				must.ErrorIs(t, err, ErrInvalidMessage, must.Sprintf("%s %q", name, address))
				test.StrContains(t, err.Error(), name)
				test.StrNotContains(t, err.Error(), "@")
			}
		}
	})

	T.Run("line breaks", func(t *testing.T) {
		t.Parallel()

		for name, field := range map[string]func(*OutboundEmailMessage) *string{
			"subject":       func(m *OutboundEmailMessage) *string { return &m.Subject },
			"to name":       func(m *OutboundEmailMessage) *string { return &m.ToName },
			"from name":     func(m *OutboundEmailMessage) *string { return &m.FromName },
			"reply-to name": func(m *OutboundEmailMessage) *string { return &m.ReplyToName },
		} {
			for _, lineBreak := range []string{"\r", "\n", "\r\n"} {
				m := valid()
				*field(m) = "hello" + lineBreak + "Bcc: b@example.com"

				err := m.Validate()
				must.ErrorIs(t, err, ErrInvalidMessage, must.Sprintf("%s with %q", name, lineBreak))
				test.StrContains(t, err.Error(), name)
			}
		}
	})

	T.Run("missing required fields", func(t *testing.T) {
		t.Parallel()

		for name, field := range map[string]func(*OutboundEmailMessage) *string{
			"to address":   func(m *OutboundEmailMessage) *string { return &m.ToAddress },
			"from address": func(m *OutboundEmailMessage) *string { return &m.FromAddress },
			"subject":      func(m *OutboundEmailMessage) *string { return &m.Subject },
			"HTML content": func(m *OutboundEmailMessage) *string { return &m.HTMLContent },
		} {
			for _, blank := range []string{"", "  "} {
				m := valid()
				*field(m) = blank

				err := m.Validate()
				must.ErrorIs(t, err, ErrInvalidMessage)
				test.StrContains(t, err.Error(), name+" is required")
			}
		}
	})
}
