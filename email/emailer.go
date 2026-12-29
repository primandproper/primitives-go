package email

import (
	"context"
	"net/mail"
	"strings"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

// ErrInvalidMessage indicates a message, or an address in one, that no provider
// was asked to send because it is malformed. The remedy is a corrected message;
// retrying the same one cannot succeed. The error wrapping it names the field at
// fault and never its contents, which may be a person's address.
var ErrInvalidMessage = platformerrors.New("invalid outbound email message")

type (
	// OutboundEmailMessage is a collection of fields that are useful for sending
	// emails.
	//
	// It carries only what an SMTP-or-API emailer needs to address and render one
	// message. Application identifiers — which user this concerns, which test
	// produced it — belong to the application's own envelope, not to the
	// platform's transport type.
	OutboundEmailMessage struct {
		ToAddress   string `json:"toAddress"`
		ToName      string `json:"toName"`
		FromAddress string `json:"fromAddress"`
		FromName    string `json:"fromName"`

		// ReplyToAddress is where a recipient's reply goes when it is not the
		// sender: a service that sends from its own domain on behalf of a
		// person who reads their own mailbox. Empty sets no Reply-To, and
		// ReplyToName is ignored without it. An address of nothing but
		// whitespace counts as empty.
		ReplyToAddress string `json:"replyToAddress,omitempty"`
		ReplyToName    string `json:"replyToName,omitempty"`

		Subject     string `json:"subject"`
		HTMLContent string `json:"htmlContent"`

		// TextContent is the plain-text alternative to HTMLContent, for clients
		// that render no HTML. It is optional; with it, the provider is sent both
		// parts of one message. It does not stand in for HTMLContent, which stays
		// required.
		TextContent string `json:"textContent,omitempty"`
	}

	// Receipt is what the provider said about a message it accepted.
	//
	// It carries no delivery status, because none is known yet: the provider
	// answers "accepted" at once and reports a delivery, bounce or complaint
	// later, over a webhook.
	Receipt struct {
		// ProviderMessageID is the provider's ID for the message, which is what
		// its webhooks name the message by. Each provider's package doc says
		// which webhook field to compare it to.
		//
		// It is empty when the provider accepted the message without naming it.
		// That is not an error: the message was sent, and an error would invite a
		// second copy.
		ProviderMessageID string `json:"providerMessageID"`
	}

	// Emailer represents a service that can send emails.
	//
	// SendEmail calls OutboundEmailMessage.Validate before anything else, and
	// returns an error matching ErrInvalidMessage without contacting the vendor
	// when it fails. The noop implementation is the exception: it accepts
	// anything.
	//
	// The receipt is non-nil exactly when the error is nil.
	Emailer interface {
		SendEmail(ctx context.Context, details *OutboundEmailMessage) (*Receipt, error)
	}
)

// FormatAddress renders a display name and address as one RFC 5322 mailbox,
// quoting and escaping the name. An empty name yields the bare address.
//
// The address must be a single bare address, such as "a@example.com". Anything
// else, a list or an address already carrying a display name included, is an
// error matching ErrInvalidMessage: it has no escaped form, and with no name to
// force quoting it would reach the provider exactly as written.
//
// It is a shared function rather than a Sprintf at each provider — as three of
// them used to have — because the escaping is load-bearing. A comma in an
// attacker-influenced display name injects extra recipients wherever the
// provider accepts a comma-separated list, which several of them do; net/mail's
// own rendering is what quotes it.
//
// Four providers carried a byte-identical copy of this and only one carried the
// reason for it, which is the argument for one home: the copy most likely to be
// deleted by somebody tidying is one of the three that looks like a formatting
// convenience.
func FormatAddress(name, address string) (string, error) {
	if !isBareAddress(address) {
		return "", platformerrors.Wrap(ErrInvalidMessage, "address is not a single bare address")
	}

	if strings.TrimSpace(name) == "" {
		return address, nil
	}

	return (&mail.Address{Name: name, Address: address}).String(), nil
}

// isBareAddress reports whether address is exactly one address and nothing else.
// Comparing the parse to its input is what rules out the forms ParseAddress
// accepts and normalizes: a display name, angle brackets, a comment, a group,
// surrounding whitespace. It rules out a quoted local part too, since the parse
// is unquoted.
func isBareAddress(address string) bool {
	parsed, err := mail.ParseAddress(address)

	return err == nil && parsed.Name == "" && parsed.Address == address
}

// HasReplyTo reports whether the message names a Reply-To address. One of
// nothing but whitespace is none.
func (m *OutboundEmailMessage) HasReplyTo() bool {
	return m != nil && strings.TrimSpace(m.ReplyToAddress) != ""
}

// ReplyTo renders the message's Reply-To as one RFC 5322 mailbox, through
// FormatAddress, or the empty string when the message names none. A provider
// that takes the mailbox as a single string sets it only when this is not
// empty.
func (m *OutboundEmailMessage) ReplyTo() (string, error) {
	if !m.HasReplyTo() {
		return "", nil
	}

	return FormatAddress(m.ReplyToName, m.ReplyToAddress)
}

// Validate reports whether the message can be handed to a provider. Every
// failure matches ErrInvalidMessage. It names one field at fault, and which one
// is unspecified when there are several.
//
// The to and from addresses, the subject, and the HTML content are required,
// whichever provider is configured. Each address, the Reply-To included when
// there is one, must be a single bare address, and neither the subject nor any
// name may contain a CR or LF, which would start a new header.
func (m *OutboundEmailMessage) Validate() error {
	if m == nil {
		return platformerrors.Wrap(ErrInvalidMessage, "message is nil")
	}

	required := map[string]string{
		"to address":   m.ToAddress,
		"from address": m.FromAddress,
		"subject":      m.Subject,
		"HTML content": m.HTMLContent,
	}
	for name, value := range required {
		if strings.TrimSpace(value) == "" {
			return platformerrors.Wrapf(ErrInvalidMessage, "%s is required", name)
		}
	}

	addresses := map[string]string{
		"to address":   m.ToAddress,
		"from address": m.FromAddress,
	}
	if m.HasReplyTo() {
		addresses["reply-to address"] = m.ReplyToAddress
	}

	for name, value := range addresses {
		if !isBareAddress(value) {
			return platformerrors.Wrapf(ErrInvalidMessage, "%s is not a single bare address", name)
		}
	}

	singleLine := map[string]string{
		"subject":       m.Subject,
		"to name":       m.ToName,
		"from name":     m.FromName,
		"reply-to name": m.ReplyToName,
	}
	for name, value := range singleLine {
		if strings.ContainsAny(value, "\r\n") {
			return platformerrors.Wrapf(ErrInvalidMessage, "%s contains a line break", name)
		}
	}

	return nil
}
