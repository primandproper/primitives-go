package ses

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
)

// sesAPI is the slice of *sesv2.Client that sdkClient calls. It is unexported
// so the SDK's request and response types stay out of this package's API, and
// an interface so the translation sdkClient does can be tested without AWS.
type sesAPI interface {
	SendEmail(ctx context.Context, params *sesv2.SendEmailInput, optFns ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error)
}

// sdkClient is the SendEmailAPI NewSESEmailer builds over the AWS SDK's SES v2
// client when it is given none. It translates, and decides nothing.
type sdkClient struct {
	api sesAPI
}

var _ SendEmailAPI = (*sdkClient)(nil)

func (c *sdkClient) SendEmail(ctx context.Context, msg *Message) (string, error) {
	input := &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(msg.From),
		Destination: &types.Destination{
			ToAddresses: msg.To,
		},
		Content: &types.EmailContent{
			Simple: &types.Message{
				Subject: &types.Content{
					Data: aws.String(msg.Subject),
				},
				Body: &types.Body{
					Html: &types.Content{
						Data: aws.String(msg.HTMLBody),
					},
				},
			},
		},
	}

	if msg.TextBody != "" {
		input.Content.Simple.Body.Text = &types.Content{Data: aws.String(msg.TextBody)}
	}

	if len(msg.ReplyTo) > 0 {
		input.ReplyToAddresses = msg.ReplyTo
	}

	out, err := c.api.SendEmail(ctx, input)
	if err != nil {
		return "", err
	}

	return aws.ToString(out.MessageId), nil
}
