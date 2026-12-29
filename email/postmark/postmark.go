package postmark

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

	"github.com/mrz1836/postmark"
)

const (
	name = "postmark_emailer"
)

var (
	_ email.Emailer = (*Emailer)(nil)

	// ErrNilConfig indicates a nil config was provided.
	ErrNilConfig = platformerrors.New("postmark config is nil")
	// ErrEmptyServerToken indicates an empty server token was provided.
	ErrEmptyServerToken = platformerrors.New("empty Postmark server token")
	// ErrNilHTTPClient indicates a nil HTTP client was provided.
	ErrNilHTTPClient = platformerrors.New("nil postmark HTTP client")
)

type (
	// Emailer uses Postmark to send email.
	Emailer struct {
		o11y           observability.Observer
		sendCounter    metrics.Int64Counter
		errorCounter   metrics.Int64Counter
		latencyHist    metrics.Float64Histogram
		client         *postmark.Client
		circuitBreaker circuitbreaking.CircuitBreaker
	}
)

// NewPostmarkEmailer returns a new Postmark-backed Emailer.
func NewPostmarkEmailer(cfg *Config, client *http.Client, opts ...Option) (*Emailer, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}

	if strings.TrimSpace(cfg.ServerToken.Reveal()) == "" {
		return nil, ErrEmptyServerToken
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

	pm := postmark.NewClient(cfg.ServerToken.Reveal(), "")
	pm.HTTPClient = client
	if cfg.BaseURL != "" {
		pm.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	}

	e := &Emailer{
		o11y:           observability.NewObserver(name, o.logger, o.tracerProvider),
		sendCounter:    sendCounter,
		errorCounter:   errorCounter,
		latencyHist:    latencyHist,
		client:         pm,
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

	pmEmail := postmark.Email{
		From:     from,
		To:       to,
		Subject:  details.Subject,
		HTMLBody: details.HTMLContent,
		TextBody: details.TextContent,
		ReplyTo:  replyTo,
	}

	resp, err := e.client.SendEmail(ctx, pmEmail)
	if err != nil {
		// net/http returns the context's cause in place of context.Canceled, so a
		// cancellation that carries one is only recognizable from ctx.
		circuitbreaking.Report(e.circuitBreaker, platformerrors.Join(err, ctx.Err()))
		e.errorCounter.Add(ctx, 1)
		return nil, op.Error(err, "sending email")
	}

	op.Set("email.message_id", resp.MessageID)

	e.circuitBreaker.Succeeded()
	e.sendCounter.Add(ctx, 1)
	return &email.Receipt{ProviderMessageID: resp.MessageID}, nil
}
