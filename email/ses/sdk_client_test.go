package ses

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// fakeSESAPI stands in for *sesv2.Client, recording the SDK request sdkClient
// built and replaying a canned SDK response.
type fakeSESAPI struct {
	input  *sesv2.SendEmailInput
	output *sesv2.SendEmailOutput
	err    error
}

func (f *fakeSESAPI) SendEmail(_ context.Context, input *sesv2.SendEmailInput, _ ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error) {
	f.input = input

	return f.output, f.err
}

func TestSDKClient_SendEmail(T *testing.T) {
	T.Parallel()

	T.Run("translates the message to a simple-content SendEmailInput", func(t *testing.T) {
		t.Parallel()

		api := &fakeSESAPI{output: &sesv2.SendEmailOutput{MessageId: aws.String("message-id")}}
		c := &sdkClient{api: api}

		// Distinct values per field so a from/to or subject/body swap fails
		// this test rather than sliding through.
		messageID, err := c.SendEmail(t.Context(), &Message{
			From:     `"Sender Name" <sender@example.com>`,
			To:       []string{`"Recipient Name" <recipient@example.com>`},
			ReplyTo:  []string{`"Owner, Studio" <owner@example.com>`},
			Subject:  "the subject line",
			HTMLBody: "<p>the html body</p>",
			TextBody: "the text body",
		})
		must.NoError(t, err)
		test.EqOp(t, "message-id", messageID)

		in := api.input
		must.NotNil(t, in)
		test.EqOp(t, `"Sender Name" <sender@example.com>`, aws.ToString(in.FromEmailAddress))

		must.NotNil(t, in.Destination)
		test.Eq(t, []string{`"Recipient Name" <recipient@example.com>`}, in.Destination.ToAddresses)
		test.Eq(t, []string{`"Owner, Studio" <owner@example.com>`}, in.ReplyToAddresses)

		must.NotNil(t, in.Content)
		must.NotNil(t, in.Content.Simple)
		must.NotNil(t, in.Content.Simple.Subject)
		test.EqOp(t, "the subject line", aws.ToString(in.Content.Simple.Subject.Data))
		must.NotNil(t, in.Content.Simple.Body)
		must.NotNil(t, in.Content.Simple.Body.Html)
		test.EqOp(t, "<p>the html body</p>", aws.ToString(in.Content.Simple.Body.Html.Data))
		must.NotNil(t, in.Content.Simple.Body.Text)
		test.EqOp(t, "the text body", aws.ToString(in.Content.Simple.Body.Text.Data))
	})

	T.Run("sends no Reply-To when the message names none", func(t *testing.T) {
		t.Parallel()

		api := &fakeSESAPI{output: &sesv2.SendEmailOutput{}}
		c := &sdkClient{api: api}

		_, err := c.SendEmail(t.Context(), &Message{From: "from@example.com", To: []string{"to@example.com"}})
		must.NoError(t, err)

		must.NotNil(t, api.input)
		test.Nil(t, api.input.ReplyToAddresses)
	})

	T.Run("sends no text part when the message has none", func(t *testing.T) {
		t.Parallel()

		api := &fakeSESAPI{output: &sesv2.SendEmailOutput{}}

		_, err := (&sdkClient{api: api}).SendEmail(t.Context(), &Message{HTMLBody: "<p>the html body</p>"})
		must.NoError(t, err)
		test.Nil(t, api.input.Content.Simple.Body.Text)
	})

	T.Run("reports an absent message ID as empty", func(t *testing.T) {
		t.Parallel()

		c := &sdkClient{api: &fakeSESAPI{output: &sesv2.SendEmailOutput{}}}

		messageID, err := c.SendEmail(t.Context(), &Message{From: "from@example.com", To: []string{"to@example.com"}})
		must.NoError(t, err)
		test.EqOp(t, "", messageID)
	})

	T.Run("returns the SDK's error as it arrived", func(t *testing.T) {
		t.Parallel()

		errSES := errors.New("ses send error")
		c := &sdkClient{api: &fakeSESAPI{err: errSES}}

		messageID, err := c.SendEmail(t.Context(), &Message{From: "from@example.com", To: []string{"to@example.com"}})
		test.ErrorIs(t, err, errSES)
		test.EqOp(t, "", messageID)
	})
}
