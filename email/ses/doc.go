/*
Package ses sends email through Amazon SES v2.

It is the only provider in this family whose credentials are not in its config.
Config names a region and nothing else; the identity SES is called with comes
from the ambient AWS credential chain — instance role, container role,
environment, shared profile — resolved at construction. Choosing SES therefore
commits a deployment to whatever IAM identity the process runs as, and to that
identity holding ses:SendEmail, rather than to a secret this module can be
handed. It also means credentials rotate underneath the Emailer without it being
rebuilt, which no key-bearing sibling does.

WithClient supplies a pre-built SendEmailAPI instead, in which case it is used
as-is and the *http.Client is not consulted; that is the seam tests and callers with
their own SES client use. With no client, the *http.Client is required, since it
is what the SDK will be configured with.

SendEmailAPI is written in this module's types, not the AWS SDK's, so an SDK
release cannot change this package's API. A caller holding a configured
*sesv2.Client forwards a Message to it:

	type sesClient struct{ c *sesv2.Client }

	func (s sesClient) SendEmail(ctx context.Context, msg *ses.Message) (string, error) {
		body := &types.Body{Html: &types.Content{Data: &msg.HTMLBody}}
		if msg.TextBody != "" {
			body.Text = &types.Content{Data: &msg.TextBody}
		}

		out, err := s.c.SendEmail(ctx, &sesv2.SendEmailInput{
			FromEmailAddress: &msg.From,
			Destination:      &types.Destination{ToAddresses: msg.To},
			ReplyToAddresses: msg.ReplyTo,
			Content: &types.EmailContent{Simple: &types.Message{
				Subject: &types.Content{Data: &msg.Subject},
				Body:    body,
			}},
		})
		if err != nil {
			return "", err
		}
		return aws.ToString(out.MessageId), nil
	}

# What one send is

SendEmail delivers one message to one recipient using the simple content shape —
a subject, an HTML body, and an optional plain-text alternative — and returns
when SES has answered with the message ID it assigned, which goes in the Receipt
and on the span. SES's event notifications report the same ID as mail.messageId.
Raw MIME, attachments, and configuration sets are not exposed. It is synchronous
and does not retry, beyond whatever the AWS SDK does internally; a failed send
scores the circuit breaker, and while that breaker is open every call returns
circuitbreaking.ErrCircuitBroken before touching the network.

Addresses are rendered through email.FormatAddress, which quotes the display
name so a comma in it cannot inject recipients.
*/
package ses
