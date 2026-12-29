package openai

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/llm"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	openaisdk "github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

const (
	// name scopes this package's spans, logs, and metrics.
	name = "openai_llm"
	// providerName is what llm.Provider.Name reports. It is the vendor rather
	// than the component, since callers use it to reason about the model, and
	// it is stable enough to persist alongside stored completions.
	providerName = "openai"
	// fallbackModel is used when neither the request nor the config names one.
	fallbackModel = "gpt-4o-mini"
	// defaultBaseURL is spelled here, rather than left to the SDK, so that the
	// SDK does not take one from OPENAI_BASE_URL that the config never named.
	defaultBaseURL = "https://api.openai.com/v1"
	// defaultCompletionTimeout bounds a Completion when Config.Timeout is unset.
	defaultCompletionTimeout = 10 * time.Minute
)

var _ llm.Provider = (*Provider)(nil)

// NewProvider creates a new OpenAI-backed LLM provider.
func NewProvider(cfg *Config, opts ...Option) (*Provider, error) {
	if cfg == nil {
		return nil, errors.New("openai config is required")
	}

	clientOpts, err := clientOptions(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "create openai provider")
	}

	client := openaisdk.NewClient(clientOpts...)

	timeout := max(0, cfg.Timeout.Duration())

	completionTimeout := timeout
	if completionTimeout == 0 {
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
		completions:       client.Chat.Completions,
		completionTimeout: completionTimeout,
		stallTimeout:      timeout,
		defaultModel:      cfg.DefaultModel,
	}, nil
}

// clientOptions translates the config into the SDK's client options.
func clientOptions(cfg *Config) ([]option.RequestOption, error) {
	key := strings.TrimSpace(cfg.APIKey.Reveal())
	if key == "" {
		return nil, errors.Wrap(llm.ErrAuthentication, "no API key configured")
	}

	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		baseURL = defaultBaseURL
	}

	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, errors.Wrap(err, "parsing base URL")
	}

	if parsed.Scheme == "" || parsed.Host == "" {
		return nil, errors.Newf("base URL %q must have a scheme and a host", baseURL)
	}

	return []option.RequestOption{
		// The SDK retries twice by default. llm promises that nothing here
		// does, and a caller wrapping calls in its own retry policy would
		// otherwise make three attempts for each one it counted.
		option.WithMaxRetries(0),
		option.WithAPIKey(key),
		option.WithBaseURL(baseURL),
	}, nil
}

// Provider is the OpenAI llm.Provider implementation. It is exported, and
// returned by NewProvider, so a caller who has chosen OpenAI can depend on that
// choice rather than on the interface every model provider shares.
type Provider struct {
	o11y         observability.Observer
	instruments  *metrics.OperationSet
	tokenCounter metrics.Int64Counter
	defaultModel string
	completions  openaisdk.ChatCompletionService
	// completionTimeout bounds a whole Completion.
	completionTimeout time.Duration
	// stallTimeout bounds each wait for a stream's next event. Zero is no bound.
	stallTimeout time.Duration
}

// Name implements llm.Provider.
func (*Provider) Name() string {
	return providerName
}

// Capabilities implements llm.Provider.
//
// Each one is demonstrated by a test that reads the request this provider sends
// or the response it decodes; see TestOpenAIProvider_Capabilities.
//
// Reasoning is false because it promises PartThinking parts, and the Chat
// Completions API never returns the reasoning itself. ReasoningEffort is still
// forwarded, and Usage.ReasoningTokens still says what it cost.
func (*Provider) Capabilities() llm.Capabilities {
	return llm.Capabilities{
		Streaming:        true,
		Tools:            true,
		Images:           true,
		Reasoning:        false,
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

	callCtx, cancel := context.WithTimeout(ctx, p.completionTimeout)
	defer cancel()

	resp, err := p.completions.New(callCtx, *params)
	if err != nil {
		p.instruments.Failed(ctx)

		return nil, op.Error(normalizeError(err), "completing request")
	}

	out := response(resp)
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

	// OpenAI omits token accounting from a stream unless asked, so a streamed
	// llm.EventDone would otherwise carry no Usage at all.
	params.StreamOptions.IncludeUsage = openaisdk.Bool(true)

	streamCtx, guard := newStallGuard(ctx, p.stallTimeout)

	// The SDK sends the request here and returns once the response headers are
	// in, so a refusal is reported by this call rather than by Stream.Err.
	guard.arm()
	upstream := p.completions.NewStreaming(streamCtx, *params)
	guard.disarm()

	if err = upstream.Err(); err != nil {
		defer op.End()
		err = guard.explain(err)
		guard.release()
		recordLatency()
		p.instruments.Failed(ctx)

		return nil, op.Error(normalizeError(err), "starting stream")
	}

	return newStream(upstream, guard, func(streamErr error, streamUsage *llm.Usage) {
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
func (p *Provider) params(req *llm.CompletionRequest, op observability.Operation) (*openaisdk.ChatCompletionNewParams, error) {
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

	return completionParams(req, model)
}
