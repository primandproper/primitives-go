package email_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/email"
	"github.com/primandproper/primitives-go/v3/email/mailgun"
	"github.com/primandproper/primitives-go/v3/email/mailjet"
	"github.com/primandproper/primitives-go/v3/email/postmark"
	"github.com/primandproper/primitives-go/v3/email/resend"
	"github.com/primandproper/primitives-go/v3/email/sendgrid"
	"github.com/primandproper/primitives-go/v3/email/ses"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// recorder is the transport every provider under test sends through. It keeps
// each request's body and answers with status. For SES, whose HTTP client would
// need AWS credentials, it stands in for the SES client instead.
type recorder struct {
	bodies []string
	status int
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}

	r.bodies = append(r.bodies, string(body))

	return &http.Response{
		StatusCode: r.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader("{}")),
		Request:    req,
	}, nil
}

func (r *recorder) SendEmail(_ context.Context, msg *ses.Message) (string, error) {
	body := msg.From + strings.Join(msg.To, "")
	if len(msg.ReplyTo) > 0 {
		body += "ReplyTo" + strings.Join(msg.ReplyTo, "")
	}

	r.bodies = append(r.bodies, body)

	return "", nil
}

// providers builds each vendor's Emailer over a recorder.
var providers = map[string]func(*testing.T, *recorder, circuitbreaking.CircuitBreaker) (email.Emailer, error){
	"mailgun": func(_ *testing.T, r *recorder, cb circuitbreaking.CircuitBreaker) (email.Emailer, error) {
		return mailgun.NewMailgunEmailer(&mailgun.Config{Domain: "example.com", PrivateAPIKey: "key"}, &http.Client{Transport: r}, cb)
	},
	"mailjet": func(_ *testing.T, r *recorder, cb circuitbreaking.CircuitBreaker) (email.Emailer, error) {
		return mailjet.NewMailjetEmailer(&mailjet.Config{APIKey: "key", SecretKey: "secret"}, &http.Client{Transport: r}, cb)
	},
	"postmark": func(_ *testing.T, r *recorder, cb circuitbreaking.CircuitBreaker) (email.Emailer, error) {
		return postmark.NewPostmarkEmailer(&postmark.Config{ServerToken: "token"}, &http.Client{Transport: r}, cb)
	},
	"resend": func(_ *testing.T, r *recorder, cb circuitbreaking.CircuitBreaker) (email.Emailer, error) {
		return resend.NewResendEmailer(&resend.Config{APIToken: "token"}, &http.Client{Transport: r}, cb)
	},
	"sendgrid": func(_ *testing.T, r *recorder, cb circuitbreaking.CircuitBreaker) (email.Emailer, error) {
		r.status = http.StatusAccepted

		return sendgrid.NewSendGridEmailer(&sendgrid.Config{APIToken: "token"}, &http.Client{Transport: r}, cb)
	},
	"ses": func(t *testing.T, r *recorder, cb circuitbreaking.CircuitBreaker) (email.Emailer, error) {
		t.Helper()

		return ses.NewSESEmailer(t.Context(), &ses.Config{Region: "us-east-1"}, nil, cb, r)
	},
}

func validMessage() *email.OutboundEmailMessage {
	return &email.OutboundEmailMessage{
		ToAddress:   "recipient@example.com",
		FromAddress: "sender@example.com",
		Subject:     "the subject line",
		HTMLContent: "<p>the html body</p>",
	}
}

func TestProviders_RejectInvalidMessages(T *testing.T) {
	T.Parallel()

	withTo := func(address string) *email.OutboundEmailMessage {
		m := validMessage()
		m.ToAddress = address

		return m
	}
	withSubject := func(subject string) *email.OutboundEmailMessage {
		m := validMessage()
		m.Subject = subject

		return m
	}
	withoutContent := validMessage()
	withoutContent.HTMLContent = ""

	messages := map[string]*email.OutboundEmailMessage{
		"nil message":          nil,
		"recipient list":       withTo("a@example.com, b@example.com"),
		"header in recipient":  withTo("a@example.com\r\nBcc: b@example.com"),
		"recipient with name":  withTo("Name <a@example.com>"),
		"CR in the subject":    withSubject("hello\rBcc: b@example.com"),
		"LF in the subject":    withSubject("hello\nBcc: b@example.com"),
		"without HTML content": withoutContent,
	}

	for providerName, build := range providers {
		for messageName, message := range messages {
			T.Run(providerName+"/"+messageName, func(t *testing.T) {
				t.Parallel()

				// The breaker has no funcs set, so consulting it at all panics: a
				// message that was never sent says nothing about the provider.
				r := &recorder{status: http.StatusOK}
				e, err := build(t, r, &circuitbreakingmock.CircuitBreakerMock{})
				must.NoError(t, err)

				must.ErrorIs(t, e.SendEmail(t.Context(), message), email.ErrInvalidMessage)
				test.SliceEmpty(t, r.bodies)
			})
		}
	}
}

func TestProviders_ReplyTo(T *testing.T) {
	T.Parallel()

	for providerName, build := range providers {
		T.Run(providerName, func(t *testing.T) {
			t.Parallel()

			r := &recorder{status: http.StatusOK}
			e, err := build(t, r, cbnoop.NewCircuitBreaker())
			must.NoError(t, err)

			// The address first, so that finding no Reply-To for the blank one
			// means something.
			for _, address := range []string{"owner@example.com", " \t"} {
				m := validMessage()
				m.ReplyToAddress = address
				must.NoError(t, e.SendEmail(t.Context(), m))
			}

			must.SliceLen(t, 2, r.bodies)
			test.True(t, namesReplyTo(r.bodies[0]))
			test.False(t, namesReplyTo(r.bodies[1]))
		})
	}
}

// namesReplyTo reports whether a request body carries a Reply-To field, under
// whichever spelling the vendor gives it: ReplyTo, reply_to, or h:Reply-To.
func namesReplyTo(body string) bool {
	return strings.Contains(strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(body)), "replyto")
}
