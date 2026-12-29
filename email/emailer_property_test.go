package email_test

import (
	"net/mail"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/email"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// TestProperty_FormatAddress_OneRecipient checks that whatever the name and
// address hold, FormatAddress either refuses them or renders a mailbox that
// reads back, as a list, as the one address it was given.
func TestProperty_FormatAddress_OneRecipient(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		// Without backslashes: net/mail leaves one bare inside the encoded word it
		// renders a non-ASCII name as, and then cannot parse its own output.
		name := strings.ReplaceAll(rapid.String().Draw(t, "name"), `\`, "")

		// Mostly near-misses: fragments that are addresses, separators and
		// quoting, which arbitrary strings almost never assemble into one.
		fragment := rapid.SampledFrom([]string{"a", "é", "b@example.com", "@", "example.com", ",", ";", ":", "<", ">", "(", ")", `"`, `\`, "[", "]", "[127.0.0.1]", " ", "\r\n", "."})
		address := rapid.OneOf(
			rapid.Just("a@example.com"),
			rapid.StringOfN(rapid.RuneFrom([]rune("ab.@,<>()[]\"\\ \r\n:;")), 0, 12, -1),
			rapid.Custom(func(t *rapid.T) string {
				var s string
				for _, f := range rapid.SliceOfN(fragment, 0, 6).Draw(t, "fragments") {
					s += f
				}

				return s
			}),
		).Draw(t, "address")

		got, err := email.FormatAddress(name, address)
		if err != nil {
			must.ErrorIs(t, err, email.ErrInvalidMessage)
			return
		}

		list, err := mail.ParseAddressList(got)
		must.NoError(t, err)
		must.SliceLen(t, 1, list)
		test.EqOp(t, address, list[0].Address)
	})
}
