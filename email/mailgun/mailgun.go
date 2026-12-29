package mailgun

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/email"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	"github.com/mailgun/mailgun-go/v4"
)

const (
	name = "mailgun_emailer"
)

var (
	_ email.Emailer = (*Emailer)(nil)

	// ErrNilConfig indicates a nil config was provided.
	ErrNilConfig = platformerrors.New("mailgun config is nil")
	// ErrEmptyDomain indicates an empty domain was provided.
	ErrEmptyDomain = platformerrors.New("empty domain")
	// ErrEmptyPrivateAPIKey indicates an empty API token was provided.
	ErrEmptyPrivateAPIKey = platformerrors.New("empty Mailgun API token")
	// ErrNilHTTPClient indicates a nil HTTP client was provided.
	ErrNilHTTPClient = platformerrors.New("nil mailgun HTTP client")
)

type (
	// Emailer uses Mailgun to send email.
	Emailer struct {
		o11y           observability.Observer
		sendCounter    metrics.Int64Counter
		errorCounter   metrics.Int64Counter
		latencyHist    metrics.Float64Histogram
		client         mailgun.Mailgun
		circuitBreaker circuitbreaking.CircuitBreaker
	}
)

// NewMailgunEmailer returns a new Mailgun-backed Emailer.
func NewMailgunEmailer(cfg *Config, client *http.Client, opts ...Option) (*Emailer, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}

	if cfg.Domain == "" {
		return nil, ErrEmptyDomain
	}

	if cfg.PrivateAPIKey == "" {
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

	mg := mailgun.NewMailgun(cfg.Domain, cfg.PrivateAPIKey.Reveal())
	mg.SetClient(client)

	// Left unset, the SDK sends to its own default host, which is the US
	// region — so an EU-provisioned account has to name its base or never be
	// reached. The trailing slash comes off because the SDK joins the base to
	// each path with one of its own.
	if base := strings.TrimSuffix(strings.TrimSpace(cfg.BaseURL), "/"); base != "" {
		mg.SetAPIBase(base)
	}

	e := &Emailer{
		o11y:           observability.NewObserver(name, o.logger, o.tracerProvider),
		sendCounter:    sendCounter,
		errorCounter:   errorCounter,
		latencyHist:    latencyHist,
		client:         mg,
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

	op.Set(keys.EmailSubjectKey, details.Subject).Set(keys.EmailToAddressKey, details.ToAddress).Set(keys.EmailFromAddressKey, details.FromAddress)

	from, err := email.FormatAddress(details.FromName, details.FromAddress)
	if err != nil {
		return nil, op.Error(err, "formatting from address")
	}

	to, err := email.FormatAddress(details.ToName, details.ToAddress)
	if err != nil {
		return nil, op.Error(err, "formatting to address")
	}

	replyTo, err := details.ReplyTo()
	if err != nil {
		return nil, op.Error(err, "formatting reply-to address")
	}

	if e.circuitBreaker.CannotProceed() {
		return nil, circuitbreaking.ErrCircuitBroken
	}

	msg := mailgun.NewMessage(
		from,
		details.Subject,
		details.TextContent,
		to,
	)
	msg.SetHTML(details.HTMLContent)

	if replyTo != "" {
		msg.SetReplyTo(replyTo)
	}

	_, rawID, err := e.client.Send(ctx, msg)
	if err != nil {
		circuitbreaking.Report(e.circuitBreaker, err)
		e.errorCounter.Add(ctx, 1)
		return nil, op.Error(err, "sending email")
	}

	// Mailgun answers with the Message-ID header as sent, angle brackets and
	// all, and its webhooks and events report the same ID without them.
	messageID := strings.TrimSuffix(strings.TrimPrefix(rawID, "<"), ">")

	op.Set("email.message_id", messageID)

	e.circuitBreaker.Succeeded()
	e.sendCounter.Add(ctx, 1)
	return &email.Receipt{ProviderMessageID: messageID}, nil
}
