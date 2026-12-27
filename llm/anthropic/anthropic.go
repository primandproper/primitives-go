package anthropic

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/llm"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	anthropicsdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

const (
	// name scopes this package's spans, logs, and metrics.
	name = "anthropic_llm"
	// providerName is what llm.Provider.Name reports. It is the vendor rather
	// than the component, since callers use it to reason about the model, and
	// it is stable enough to persist alongside stored completions.
	providerName = "anthropic"
	// fallbackModel is used when neither the request nor the config names one.
	//
	// It is deliberately a current, non-dated model alias rather than a pinned
	// snapshot: a dated ID retires on a published schedule and then starts
	// 404ing with no code change on this side, which is a failure that shows up
	// in production on a date nobody wrote down. The alias tracks the model.
	//
	// Sonnet tier is the default because this is what a caller who named no
	// model at all gets — a library should not silently select the most
	// expensive option on their behalf.
	fallbackModel = "claude-sonnet-5"
	// defaultCompletionTimeout bounds a Completion when Config.Timeout is unset.
	// It is the SDK's own default, spelled here because the SDK otherwise
	// refuses, before sending, any non-streaming request whose max_tokens it
	// estimates would outlast it, which includes every high-effort one.
	defaultCompletionTimeout = 10 * time.Minute

	// envAPIKey and envBaseURL are the variables the SDK falls back to for a
	// value the config leaves empty.
	envAPIKey  = "ANTHROPIC_API_KEY" //nolint:gosec // The variable's name, not a credential.
	envBaseURL = "ANTHROPIC_BASE_URL"
)

var _ llm.Provider = (*Provider)(nil)

// NewProvider creates a new Anthropic-backed LLM provider.
func NewProvider(cfg *Config, opts ...Option) (*Provider, error) {
	if cfg == nil {
		return nil, errors.New("anthropic config is required")
	}

	clientOpts, err := clientOptions(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "create anthropic provider")
	}

	client := anthropicsdk.NewClient(clientOpts...)

	completionTimeout := cfg.Timeout.Duration()
	if completionTimeout <= 0 {
		completionTimeout = defaultCompletionTimeout
	}

	o := newOptions(opts)
	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	instruments, err := metrics.NewOperationSet(o.metricsProvider, name)
	if err != nil {
		return nil, err
	}

	tokenCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_tokens", name))
	if err != nil {
		return nil, errors.Wrap(err, "creating token counter")
	}

	return &Provider{
		o11y:              observability.NewObserver(name, o.logger, o.tracerProvider),
		instruments:       instruments,
		tokenCounter:      tokenCounter,
		messages:          client.Messages,
		completionTimeout: completionTimeout,
		defaultModel:      cfg.DefaultModel,
	}, nil
}

// clientOptions translates the config into the SDK's client options.
func clientOptions(cfg *Config) ([]option.RequestOption, error) {
	httpClient := &http.Client{}
	if cfg.Timeout > 0 {
		httpClient.Timeout = cfg.Timeout.Duration()
	}

	clientOpts := []option.RequestOption{
		// The SDK retries twice by default. llm promises that nothing here
		// does, and a caller wrapping calls in its own retry policy would
		// otherwise make three attempts for each one it counted.
		option.WithMaxRetries(0),
		option.WithHTTPClient(httpClient),
	}

	if key := cfg.APIKey.Reveal(); key != "" {
		clientOpts = append(clientOpts, option.WithAPIKey(key))
	} else if os.Getenv(envAPIKey) == "" {
		return nil, errors.Wrap(llm.ErrAuthentication, "no API key configured")
	}

	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = os.Getenv(envBaseURL)
	}

	if baseURL = strings.TrimSpace(baseURL); baseURL != "" {
		parsed, err := url.Parse(baseURL)
		if err != nil {
			return nil, errors.Wrap(err, "parsing base URL")
		}

		if parsed.Scheme == "" || parsed.Host == "" {
			return nil, errors.Newf("base URL %q must have a scheme and a host", baseURL)
		}

		clientOpts = append(clientOpts, option.WithBaseURL(baseURL))
	}

	return clientOpts, nil
}

// Provider is the Anthropic llm.Provider implementation. It is exported, and
// returned by NewProvider, so a caller who has chosen Anthropic can depend on that
// choice rather than on the interface every model provider shares.
type Provider struct {
	o11y              observability.Observer
	instruments       *metrics.OperationSet
	tokenCounter      metrics.Int64Counter
	defaultModel      string
	messages          anthropicsdk.MessageService
	completionTimeout time.Duration
}

// Name implements llm.Provider.
func (*Provider) Name() string {
	return providerName
}

// Capabilities implements llm.Provider.
//
// Each one is demonstrated by a test that reads the request this provider sends
// or the response it decodes; see TestAnthropicProvider_Capabilities.
func (*Provider) Capabilities() llm.Capabilities {
	return llm.Capabilities{
		Streaming:        true,
		Tools:            true,
		Images:           true,
		Reasoning:        true,
		StructuredOutput: true,
	}
}

// Completion implements llm.Provider.
//
// It does not retry. A rate limit comes back as an error matching
// llm.ErrRateLimited — usually a *llm.RateLimitError carrying the provider's
// advice about how long to wait — and choosing a backoff against that advice is
// the caller's job, since only the caller knows its own deadline.
func (p *Provider) Completion(ctx context.Context, req *llm.CompletionRequest) (*llm.CompletionResponse, error) {
	ctx, op := p.o11y.Begin(ctx)
	defer op.End()

	// Counted here, before anything can fail, so _requests means the same thing
	// in Completion as it does in Stream. It used to be incremented only after a
	// successful call here and before the call in Stream, so one counter name
	// meant "successes" on one method and "attempts" on the other — and
	// _requests minus _errors was a number with no interpretation at all.
	p.instruments.Attempt(ctx)

	defer op.Time(ctx, nil, p.instruments.Latency)()

	params, err := p.params(req, op)
	if err != nil {
		p.instruments.Failed(ctx)

		return nil, op.Error(err, "building request")
	}

	msg, err := p.messages.New(ctx, *params, option.WithRequestTimeout(p.completionTimeout))
	if err != nil {
		p.instruments.Failed(ctx)

		return nil, op.Error(normalizeError(err), "completing request")
	}

	out := response(msg)
	p.recordUsage(ctx, op, out.Usage)
	op.Set("llm.stop_reason", string(out.StopReason))

	return out, nil
}

// Stream implements llm.Provider.
//
// The span and the latency measurement cover the whole stream rather than the
// call that starts it, which is why they are ended by the returned stream's
// finish hook instead of a defer here. A consumer that abandons the stream
// without closing it leaves both open; llm.Stream documents Close as mandatory
// for exactly this reason.
func (p *Provider) Stream(ctx context.Context, req *llm.CompletionRequest) (llm.Stream, error) {
	ctx, op := p.o11y.Begin(ctx)

	// Counted before anything can fail, as in Completion, so that _errors never
	// exceeds _requests.
	p.instruments.Attempt(ctx)
	recordLatency := op.Time(ctx, nil, p.instruments.Latency)

	params, err := p.params(req, op)
	if err != nil {
		defer op.End()
		recordLatency()
		p.instruments.Failed(ctx)

		return nil, op.Error(err, "building request")
	}

	streamCtx, cancel := context.WithCancel(ctx)

	// The SDK sends the request here and returns once the response headers are
	// in, so a refusal is reported by this call rather than by Stream.Err.
	upstream := p.messages.NewStreaming(streamCtx, *params)
	if err = upstream.Err(); err != nil {
		defer op.End()
		cancel()
		recordLatency()
		p.instruments.Failed(ctx)

		return nil, op.Error(normalizeError(err), "starting stream")
	}

	return newStream(upstream, func(streamErr error, streamUsage *llm.Usage) {
		cancel()
		recordLatency()
		p.recordUsage(ctx, op, streamUsage)

		if streamErr != nil {
			p.instruments.Failed(ctx)
			op.Acknowledge(streamErr, "streaming completion")
		}

		op.End()
	}), nil
}

// recordUsage puts a request's token accounting on the span and the token
// counter.
//
// A stream only learns its usage near the end, so it arrives here through the
// stream's finish hook rather than when Stream returns.
func (p *Provider) recordUsage(ctx context.Context, op observability.Operation, u *llm.Usage) {
	if u == nil {
		return
	}

	op.Set("llm.tokens.total", u.TotalTokens)
	p.tokenCounter.Add(ctx, int64(u.TotalTokens))
}

// params resolves the model and translates the request, recording what was
// asked for on the operation either way.
func (p *Provider) params(req *llm.CompletionRequest, op observability.Operation) (*anthropicsdk.MessageNewParams, error) {
	model := ""
	messageCount := 0
	if req != nil {
		model = req.Model
		messageCount = len(req.Messages)
	}

	if model == "" {
		model = p.defaultModel
	}
	if model == "" {
		model = fallbackModel
	}

	op.Set("llm.model", model).Set("llm.message_count", messageCount)

	return messageParams(req, model)
}
