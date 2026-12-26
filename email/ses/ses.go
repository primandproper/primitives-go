package ses

import (
	"context"
	"fmt"
	"net/http"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	"github.com/primandproper/primitives-go/v3/email"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
)

const (
	name = "ses_emailer"
)

var (
	_ email.Emailer = (*Emailer)(nil)

	// ErrNilConfig indicates a nil config was provided.
	ErrNilConfig = platformerrors.New("ses config is nil")
	// ErrEmptyRegion indicates an empty AWS region was provided.
	ErrEmptyRegion = platformerrors.New("empty AWS region")
	// ErrNilHTTPClient indicates a nil HTTP client was provided.
	ErrNilHTTPClient = platformerrors.New("nil SES HTTP client")
)

// SendEmailAPI is the SES v2 SendEmail call, in this module's terms rather than
// the SDK's, so an AWS SDK release cannot change this package's API.
// NewSESEmailer builds one over the SDK's client when it is given none; a
// caller holding a configured *sesv2.Client of its own satisfies it with a few
// lines that render a Message as a SendEmailInput, as the package doc shows.
//
// SendEmail sends msg as one simple-content message and returns the message ID
// SES assigned it. Errors are returned as the service reported them.
type SendEmailAPI interface {
	SendEmail(ctx context.Context, msg *Message) (string, error)
}

// Message is one outbound message as the Emailer hands it to SendEmailAPI.
// Every address is already rendered through email.FormatAddress, display name
// and all, so an implementation sends the strings as they are.
type Message struct {
	// From is the sender, rendered.
	From string
	// Subject is the subject line.
	Subject string
	// HTMLBody is the message body, as HTML.
	HTMLBody string
	// To holds the recipients, rendered.
	To []string
	// ReplyTo holds the Reply-To addresses, rendered, and is empty when the
	// message names none.
	ReplyTo []string
}

// Emailer uses AWS SES v2 to send email.
type Emailer struct {
	o11y           observability.Observer
	sendCounter    metrics.Int64Counter
	errorCounter   metrics.Int64Counter
	latencyHist    metrics.Float64Histogram
	client         SendEmailAPI
	circuitBreaker circuitbreaking.CircuitBreaker
}

// NewSESEmailer returns a new AWS SES-backed Emailer.
// If sesClient is non-nil it is used directly; otherwise a new SES v2 client
// is created from the default AWS credential chain using the provided HTTP client.
func NewSESEmailer(ctx context.Context, cfg *Config, httpClient *http.Client, circuitBreaker circuitbreaking.CircuitBreaker, sesClient SendEmailAPI, opts ...Option) (*Emailer, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}

	if cfg.Region == "" {
		return nil, ErrEmptyRegion
	}

	if sesClient == nil && httpClient == nil {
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

	if sesClient != nil {
		return &Emailer{
			o11y:           observability.NewObserver(name, o.logger, o.tracerProvider),
			sendCounter:    sendCounter,
			errorCounter:   errorCounter,
			latencyHist:    latencyHist,
			client:         sesClient,
			circuitBreaker: circuitBreaker,
		}, nil
	}

	awsCfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(cfg.Region),
		awsconfig.WithHTTPClient(httpClient),
	)
	if err != nil {
		return nil, platformerrors.Wrap(err, "loading AWS config")
	}

	return &Emailer{
		o11y:           observability.NewObserver(name, o.logger, o.tracerProvider),
		sendCounter:    sendCounter,
		errorCounter:   errorCounter,
		latencyHist:    latencyHist,
		client:         &sdkClient{api: sesv2.NewFromConfig(awsCfg)},
		circuitBreaker: circuitBreaker,
	}, nil
}

// SendEmail sends an email via AWS SES v2.
func (e *Emailer) SendEmail(ctx context.Context, details *email.OutboundEmailMessage) error {
	ctx, op := e.o11y.Begin(ctx)
	defer op.End()

	if err := details.Validate(); err != nil {
		return op.Error(err, "validating email")
	}

	defer op.Time(ctx, nil, e.latencyHist)()

	op.Set(keys.EmailSubjectKey, details.Subject).Set(keys.EmailToAddressKey, details.ToAddress).Set(keys.EmailFromAddressKey, details.FromAddress)

	from, err := email.FormatAddress(details.FromName, details.FromAddress)
	if err != nil {
		return op.Error(err, "formatting from address")
	}

	to, err := email.FormatAddress(details.ToName, details.ToAddress)
	if err != nil {
		return op.Error(err, "formatting to address")
	}

	replyTo, err := details.ReplyTo()
	if err != nil {
		return op.Error(err, "formatting reply-to address")
	}

	if e.circuitBreaker.CannotProceed() {
		return circuitbreaking.ErrCircuitBroken
	}

	msg := &Message{
		From:     from,
		To:       []string{to},
		Subject:  details.Subject,
		HTMLBody: details.HTMLContent,
	}

	if replyTo != "" {
		msg.ReplyTo = []string{replyTo}
	}

	messageID, err := e.client.SendEmail(ctx, msg)
	if err != nil {
		circuitbreaking.Report(e.circuitBreaker, err)
		e.errorCounter.Add(ctx, 1)
		return op.Error(err, "sending email")
	}

	op.Set("email.message_id", messageID)

	e.circuitBreaker.Succeeded()
	e.sendCounter.Add(ctx, 1)
	return nil
}
