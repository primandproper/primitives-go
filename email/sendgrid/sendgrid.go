package sendgrid

import (
	"context"
	"fmt"
	"net/http"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/email"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	"github.com/sendgrid/rest"
	"github.com/sendgrid/sendgrid-go"
	"github.com/sendgrid/sendgrid-go/helpers/mail"
)

const (
	name = "sendgrid_emailer"

	// messageIDHeader carries the ID SendGrid assigned an accepted send, whose
	// 202 has no body to put it in.
	messageIDHeader = "X-Message-Id"
)

var (
	_ email.Emailer = (*Emailer)(nil)
	// ErrNilConfig indicates a nil config was provided.
	ErrNilConfig = platformerrors.New("SendGrid config is nil")
	// ErrEmptyAPIToken indicates an empty API token was provided.
	ErrEmptyAPIToken = platformerrors.New("empty Sendgrid API token")
	// ErrNilHTTPClient indicates a nil HTTP client was provided.
	ErrNilHTTPClient = platformerrors.New("nil sendgrid HTTP client")
)

type (
	// Emailer uses SendGrid to send email.
	Emailer struct {
		o11y           observability.Observer
		sendCounter    metrics.Int64Counter
		errorCounter   metrics.Int64Counter
		latencyHist    metrics.Float64Histogram
		circuitBreaker circuitbreaking.CircuitBreaker
		client         *sendgrid.Client
		restClient     *rest.Client
	}
)

// NewSendGridEmailer returns a new SendGrid-backed Emailer.
func NewSendGridEmailer(cfg *Config, client *http.Client, opts ...Option) (*Emailer, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}

	if cfg.APIToken == "" {
		return nil, ErrEmptyAPIToken
	}

	if client == nil {
		return nil, ErrNilHTTPClient
	}

	o := newOptions(opts)

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	sendCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_sends", name))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating send counter")
	}

	errorCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_errors", name))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating error counter")
	}

	latencyHist, err := mp.NewFloat64Histogram(fmt.Sprintf("%s_latency_ms", name))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating latency histogram")
	}

	e := &Emailer{
		o11y:           observability.NewObserver(name, o.logger, o.tracerProvider),
		sendCounter:    sendCounter,
		errorCounter:   errorCounter,
		latencyHist:    latencyHist,
		client:         sendgrid.NewSendClient(cfg.APIToken.Reveal()),
		restClient:     &rest.Client{HTTPClient: client},
		circuitBreaker: circuitbreakingcfg.EnsureCircuitBreaker(o.circuitBreaker, circuitbreakingcfg.WithLogger(o.logger)),
	}

	return e, nil
}

// ErrSendgridAPIResponse indicates an error occurred in SendGrid.
var ErrSendgridAPIResponse = platformerrors.New("sendgrid request error")

// SendEmail sends an email.
func (e *Emailer) SendEmail(ctx context.Context, details *email.OutboundEmailMessage) (*email.Receipt, error) {
	ctx, op := e.o11y.Begin(ctx)
	defer op.End()

	if err := details.Validate(); err != nil {
		return nil, op.Error(err, "validating email")
	}

	defer op.Time(ctx, nil, e.latencyHist)()

	op.Set(keys.EmailToAddressKey, details.ToAddress).Set(keys.EmailFromAddressKey, details.FromAddress).Set(keys.EmailSubjectKey, details.Subject)

	if e.circuitBreaker.CannotProceed() {
		return nil, circuitbreaking.ErrCircuitBroken
	}

	to := mail.NewEmail(details.ToName, details.ToAddress)
	from := mail.NewEmail(details.FromName, details.FromAddress)
	message := mail.NewSingleEmail(from, details.Subject, to, details.TextContent, details.HTMLContent)
	if details.HasReplyTo() {
		message.SetReplyTo(mail.NewEmail(details.ReplyToName, details.ReplyToAddress))
	}

	req := e.client.Request
	req.Body = mail.GetRequestBody(message)
	res, err := e.restClient.SendWithContext(ctx, req)
	if err != nil {
		e.errorCounter.Add(ctx, 1)
		circuitbreaking.Report(e.circuitBreaker, err)
		return nil, observability.PrepareError(err, op.Span(), "sending email")
	}

	// Fun fact: if your account is limited and not able to send an email, there is
	// no distinguishing feature of the response to let you know. Thanks, SendGrid!
	if res.StatusCode != http.StatusAccepted {
		op.Logger().Info("sending email yielded an invalid response")
		e.circuitBreaker.Failed()
		e.errorCounter.Add(ctx, 1)
		return nil, observability.PrepareError(ErrSendgridAPIResponse, op.Span(), "sending email yielded a %d response", res.StatusCode)
	}

	messageID := http.Header(res.Headers).Get(messageIDHeader)

	op.Set("email.message_id", messageID)

	e.circuitBreaker.Succeeded()
	e.sendCounter.Add(ctx, 1)
	return &email.Receipt{ProviderMessageID: messageID}, nil
}
