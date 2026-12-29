package mailjet

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/email"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	"github.com/mailjet/mailjet-apiv3-go/v4"
)

const (
	name = "mailjet_emailer"
)

var (
	_ email.Emailer = (*Emailer)(nil)

	// ErrNilConfig indicates a nil config was provided.
	ErrNilConfig = platformerrors.New("mailjet config is nil")
	// ErrEmptySecretKey indicates an empty secret key was provided.
	ErrEmptySecretKey = platformerrors.New("empty Mailjet secret key")
	// ErrEmptyPrivateAPIKey indicates an empty API token was provided.
	ErrEmptyPrivateAPIKey = platformerrors.New("empty Mailjet API token")
	// ErrNilHTTPClient indicates a nil HTTP client was provided.
	ErrNilHTTPClient = platformerrors.New("nil mailjet HTTP client")
)

type (
	mailjetClient interface {
		SendMailV31(data *mailjet.MessagesV31, options ...mailjet.RequestOptions) (*mailjet.ResultsV31, error)
	}

	// Emailer uses Mailjet to send email.
	Emailer struct {
		o11y           observability.Observer
		sendCounter    metrics.Int64Counter
		errorCounter   metrics.Int64Counter
		latencyHist    metrics.Float64Histogram
		client         mailjetClient
		circuitBreaker circuitbreaking.CircuitBreaker
	}
)

// NewMailjetEmailer returns a new Mailjet-backed Emailer.
func NewMailjetEmailer(cfg *Config, client *http.Client, opts ...Option) (*Emailer, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}

	if cfg.SecretKey == "" {
		return nil, ErrEmptySecretKey
	}

	if cfg.APIKey == "" {
		return nil, ErrEmptyPrivateAPIKey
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

	mj := mailjet.NewMailjetClient(cfg.APIKey.Reveal(), cfg.SecretKey.Reveal())
	mj.SetClient(client)

	e := &Emailer{
		o11y:           observability.NewObserver(name, o.logger, o.tracerProvider),
		sendCounter:    sendCounter,
		errorCounter:   errorCounter,
		latencyHist:    latencyHist,
		client:         mj,
		circuitBreaker: circuitbreakingcfg.EnsureCircuitBreaker(o.circuitBreaker, circuitbreakingcfg.WithLogger(o.logger)),
	}

	return e, nil
}

// SendEmail sends an email.
func (e *Emailer) SendEmail(ctx context.Context, details *email.OutboundEmailMessage) (*email.Receipt, error) {
	ctx, op := e.o11y.Begin(ctx)
	defer op.End()

	if err := details.Validate(); err != nil {
		return nil, op.Error(err, "validating email")
	}

	defer op.Time(ctx, nil, e.latencyHist)()

	if e.circuitBreaker.CannotProceed() {
		return nil, circuitbreaking.ErrCircuitBroken
	}

	op.Set(keys.EmailSubjectKey, details.Subject).Set(keys.EmailToAddressKey, details.ToAddress).Set(keys.EmailFromAddressKey, details.FromAddress)

	messagesInfo := []mailjet.InfoMessagesV31{
		{
			From: &mailjet.RecipientV31{
				Email: details.FromAddress,
				Name:  details.FromName,
			},
			To: &mailjet.RecipientsV31{
				mailjet.RecipientV31{
					Email: details.ToAddress,
					Name:  details.ToName,
				},
			},
			Subject:  details.Subject,
			HTMLPart: details.HTMLContent,
			TextPart: details.TextContent,
		},
	}

	if details.HasReplyTo() {
		messagesInfo[0].ReplyTo = &mailjet.RecipientV31{
			Email: details.ReplyToAddress,
			Name:  details.ReplyToName,
		}
	}

	results, err := e.client.SendMailV31(&mailjet.MessagesV31{Info: messagesInfo}, mailjet.WithContext(ctx))
	if err != nil {
		// mailjet-apiv3-go formats the transport error into text, so a
		// cancellation is only recognizable from ctx.
		circuitbreaking.Report(e.circuitBreaker, platformerrors.Join(err, ctx.Err()))
		e.errorCounter.Add(ctx, 1)
		return nil, op.Error(err, "sending email")
	}

	messageID := sentMessageID(results)

	op.Set("email.message_id", messageID)

	e.circuitBreaker.Succeeded()
	e.sendCounter.Add(ctx, 1)
	return &email.Receipt{ProviderMessageID: messageID}, nil
}

// sentMessageID is the ID Mailjet assigned the one recipient of a send, in
// decimal, or empty when the response named none. A send Mailjet accepted is not
// failed for want of an ID: reporting it as an error would invite a second copy.
func sentMessageID(results *mailjet.ResultsV31) string {
	if results == nil || len(results.ResultsV31) == 0 || len(results.ResultsV31[0].To) == 0 {
		return ""
	}

	id := results.ResultsV31[0].To[0].MessageID
	if id == 0 {
		return ""
	}

	return strconv.FormatInt(id, 10)
}
