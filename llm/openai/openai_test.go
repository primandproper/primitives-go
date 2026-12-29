package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/llm"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/metrics/metricstest"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

// newRecordingProvider builds a provider with a RecordingObserver swapped in, so a
// test can both drive Completion and assert which fields it observed.
func newRecordingProvider(t *testing.T, cfg *Config) (*Provider, *observability.RecordingObserver) {
	t.Helper()

	prov, err := NewProvider(cfg)
	must.NoError(t, err)
	must.NotNil(t, prov)

	obs := observability.NewRecordingObserver()
	prov.o11y = obs

	return prov, obs
}

// stubServer stands in for the Chat Completions API. It records every request body and
// answers through respond, which is given how many requests came before.
type stubServer struct {
	respond func(w http.ResponseWriter, r *http.Request, prior int)
	url     string
	bodies  []map[string]any
	mu      sync.Mutex
}

func newStubServer(t *testing.T, respond func(w http.ResponseWriter, r *http.Request, prior int)) *stubServer {
	t.Helper()

	s := &stubServer{respond: respond}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		test.EqOp(t, "/v1/chat/completions", r.URL.Path)
		test.EqOp(t, http.MethodPost, r.Method)
		test.EqOp(t, "Bearer test-key", r.Header.Get("Authorization"))

		var body map[string]any
		test.NoError(t, json.NewDecoder(r.Body).Decode(&body))

		s.mu.Lock()
		prior := len(s.bodies)
		s.bodies = append(s.bodies, body)
		s.mu.Unlock()

		s.respond(w, r, prior)
	}))
	t.Cleanup(ts.Close)
	s.url = ts.URL + "/v1"

	return s
}

func (s *stubServer) requests() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]map[string]any(nil), s.bodies...)
}

// provider builds a provider pointed at the stub.
func (s *stubServer) provider(t *testing.T) (*Provider, *observability.RecordingObserver) {
	t.Helper()

	return newRecordingProvider(t, &Config{APIKey: "test-key", BaseURL: s.url})
}

// replyJSON answers every request with one JSON document.
func replyJSON(status int, body string) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

// replyChunks answers every request with a server-sent event stream, ended the
// way OpenAI ends one.
func replyChunks(chunks ...string) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, r *http.Request, prior int) {
		replyPartially(chunks...)(w, r, prior)
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}
}

// replyPartially is replyChunks without the end.
func replyPartially(chunks ...string) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "text/event-stream")

		for _, chunk := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
		}
	}
}

// completionJSON is a Chat Completions response with the given message.
func completionJSON(finishReason, message string) string {
	return fmt.Sprintf(`{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"gpt-4o-mini-2024-07-18",
		"choices":[{"index":0,"message":%s,"finish_reason":%q}],
		"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"completion_tokens_details":{"reasoning_tokens":2}}}`,
		message, finishReason)
}

func textJSON(text string) string {
	return fmt.Sprintf(`{"role":"assistant","content":%q,"refusal":null}`, text)
}

// deltaChunk is a streamed chunk that does not end the response.
func deltaChunk(delta string) string {
	return fmt.Sprintf(`{"id":"chatcmpl-test","object":"chat.completion.chunk","choices":[{"index":0,"delta":%s,"finish_reason":null}],"usage":null}`, delta)
}

// finishChunk is the chunk that does.
func finishChunk(reason string) string {
	return fmt.Sprintf(`{"id":"chatcmpl-test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":%q}],"usage":null}`, reason)
}

// usageChunk is the one that follows it when usage was asked for.
const usageChunk = `{"id":"chatcmpl-test","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5,"completion_tokens_details":{"reasoning_tokens":1}}}`

func helloRequest() *llm.CompletionRequest {
	return &llm.CompletionRequest{Messages: []llm.Message{llm.UserText("Hi")}}
}

func TestNewProvider(T *testing.T) {
	T.Parallel()

	T.Run("with nil config", func(t *testing.T) {
		t.Parallel()

		provider, err := NewProvider(nil)
		must.Error(t, err)
		must.Nil(t, provider)
	})

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		provider, err := NewProvider(&Config{APIKey: "test-key"})
		must.NoError(t, err)
		must.NotNil(t, provider)
	})

	T.Run("with base URL and timeout", func(t *testing.T) {
		t.Parallel()

		provider, err := NewProvider(
			&Config{
				APIKey:       "test-key",
				BaseURL:      "https://custom.example.com/v1",
				DefaultModel: "gpt-4o",
			},
		)
		must.NoError(t, err)
		must.NotNil(t, provider)
	})

	T.Run("with timeout", func(t *testing.T) {
		t.Parallel()

		provider, err := NewProvider(&Config{
			APIKey:  "test-key",
			Timeout: config.Duration(5 * time.Second),
		})
		must.NoError(t, err)
		must.NotNil(t, provider)
	})

	T.Run("with no API key", func(t *testing.T) {
		t.Parallel()

		provider, err := NewProvider(&Config{APIKey: " "})
		must.ErrorIs(t, err, llm.ErrAuthentication)
		must.Nil(t, provider)
	})

	T.Run("with a base URL the client rejects", func(t *testing.T) {
		t.Parallel()

		// A scheme-less base URL is refused by the underlying client, and the
		// failure has to come back from the constructor rather than surfacing
		// later as a confusing per-request error.
		provider, err := NewProvider(&Config{APIKey: "test-key", BaseURL: "example.com/no-scheme"})
		must.Error(t, err)
		must.Nil(t, provider)
	})

	T.Run("with error creating request counter", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, name+"_requests", counterName)
				return metricstest.Int64Counter(t, "x"), errors.New("arbitrary")
			},
		}

		provider, err := NewProvider(&Config{APIKey: "test-key"}, WithMetricsProvider(mp))
		must.Error(t, err)
		must.Nil(t, provider)

		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})

	T.Run("with error creating error counter", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				switch counterName {
				case name + "_requests":
					return metricstest.Int64Counter(t, "x"), nil
				case name + "_errors":
					return metricstest.Int64Counter(t, "x"), errors.New("arbitrary")
				}
				t.Fatalf("unexpected NewInt64Counter call: %q", counterName)
				return nil, nil
			},
		}

		provider, err := NewProvider(&Config{APIKey: "test-key"}, WithMetricsProvider(mp))
		must.Error(t, err)
		must.Nil(t, provider)

		// requests, then the error counter that failed.
		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
	})

	T.Run("with error creating latency histogram", func(t *testing.T) {
		t.Parallel()

		noopMP := metricsnoop.NewMetricsProvider()
		h, histErr := noopMP.NewFloat64Histogram("test")
		must.NoError(t, histErr)

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(_ string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				return metricstest.Int64Counter(t, "x"), nil
			},
			NewFloat64HistogramFunc: func(histName string, _ ...metric.Float64HistogramOption) (metrics.Float64Histogram, error) {
				test.EqOp(t, name+"_latency_ms", histName)
				return h, errors.New("arbitrary")
			},
		}

		provider, err := NewProvider(&Config{APIKey: "test-key"}, WithMetricsProvider(mp))
		must.Error(t, err)
		must.Nil(t, provider)

		// The set builds requests and errors before its histogram, and the
		// token counter is this provider's own, built after the set — so a
		// histogram that fails is reached with two counters made, not three.
		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
		test.SliceLen(t, 1, mp.NewFloat64HistogramCalls())
	})
}

func TestOpenAIProvider_Name(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		provider, err := NewProvider(&Config{APIKey: "test-key"})
		must.NoError(t, err)

		// The vendor, not the component: callers persist this alongside stored
		// completions, so it must not drift with the metric name.
		test.EqOp(t, "openai", provider.Name())
	})
}

// TestOpenAIProvider_Capabilities pins the report and, for each capability in
// it, that a request using the feature carries it to the API and the answer
// comes back. Streaming is TestOpenAIProvider_Stream.
func TestOpenAIProvider_Capabilities(T *testing.T) {
	T.Parallel()

	T.Run("reports what the subtests below demonstrate", func(t *testing.T) {
		t.Parallel()

		provider, err := NewProvider(&Config{APIKey: "test-key"})
		must.NoError(t, err)

		test.Eq(t, llm.Capabilities{
			Streaming:        true,
			Tools:            true,
			Images:           true,
			Reasoning:        false,
			StructuredOutput: true,
		}, provider.Capabilities())
	})

	T.Run("structured output", func(t *testing.T) {
		t.Parallel()

		for _, strict := range []bool{true, false} {
			server := newStubServer(t, replyJSON(http.StatusOK, completionJSON("stop", textJSON(`{"city":"Paris"}`))))
			provider, _ := server.provider(t)

			schema := map[string]any{
				"type":                 "object",
				"properties":           map[string]any{"city": map[string]any{"type": "string"}},
				"required":             []any{"city"},
				"additionalProperties": false,
			}

			req := helloRequest()
			req.ResponseFormat = &llm.ResponseFormat{Name: "answer", Strict: strict, Schema: schema}

			result, err := provider.Completion(t.Context(), req)
			must.NoError(t, err)
			test.EqOp(t, `{"city":"Paris"}`, result.Text())

			must.SliceLen(t, 1, server.requests())
			test.Eq(t, any(map[string]any{
				"type":        "json_schema",
				"json_schema": map[string]any{"name": "answer", "strict": strict, "schema": schema},
			}), server.requests()[0]["response_format"])
		}
	})

	T.Run("tools, with their schemas whole", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyJSON(http.StatusOK, completionJSON("tool_calls",
			`{"role":"assistant","content":null,"tool_calls":[
				{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"x\"}"}},
				{"id":"call_2","type":"function","function":{"name":"now","arguments":""}}
			]}`)))
		provider, _ := server.provider(t)

		schema := map[string]any{
			"$schema":     "https://json-schema.org/draft/2020-12/schema",
			"type":        "object",
			"description": "a lookup",
			"$defs": map[string]any{
				"unit": map[string]any{"type": "string", "enum": []any{"celsius", "fahrenheit"}},
			},
			"properties": map[string]any{
				"unit":  map[string]any{"$ref": "#/$defs/unit"},
				"where": map[string]any{"enum": []any{"here", nil}, "default": nil},
			},
			"required":             []any{"unit"},
			"additionalProperties": false,
		}

		req := helloRequest()
		req.Tools = []llm.Tool{{Name: "lookup", Description: "looks things up", Schema: schema}, {Name: "now"}}

		result, err := provider.Completion(t.Context(), req)
		must.NoError(t, err)

		must.SliceLen(t, 1, server.requests())
		test.Eq(t, any([]any{
			map[string]any{"type": "function", "function": map[string]any{
				"name":        "lookup",
				"description": "looks things up",
				"parameters":  schema,
			}},
			map[string]any{"type": "function", "function": map[string]any{"name": "now"}},
		}), server.requests()[0]["tools"])

		test.EqOp(t, llm.StopReasonToolUse, result.StopReason)
		test.Eq(t, []llm.ToolUse{
			{ID: "call_1", Name: "lookup", Input: json.RawMessage(`{"q":"x"}`)},
			{ID: "call_2", Name: "now", Input: json.RawMessage(`{}`)},
		}, result.ToolUses())
	})

	T.Run("images", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyJSON(http.StatusOK, completionJSON("stop", textJSON("a cat"))))
		provider, _ := server.provider(t)

		_, err := provider.Completion(t.Context(), &llm.CompletionRequest{Messages: []llm.Message{{
			Role: llm.RoleUser,
			Content: []llm.Part{
				// The bytes win over the URL.
				{Type: llm.PartImage, Image: &llm.Image{Data: []byte("bytes"), MediaType: "image/png", URL: "https://example.com/no.png"}},
				{Type: llm.PartText, Text: "what is this?"},
				{Type: llm.PartImage, Image: &llm.Image{URL: "https://example.com/cat.png"}},
			},
		}}})
		must.NoError(t, err)

		must.SliceLen(t, 1, server.requests())
		test.Eq(t, any([]any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,Ynl0ZXM="}},
			map[string]any{"type": "text", "text": "what is this?"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/cat.png"}},
		}}}), server.requests()[0]["messages"])
	})
}

func TestOpenAIProvider_Completion(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyJSON(http.StatusOK, completionJSON("stop", textJSON("Hello!"))))
		provider, obs := server.provider(t)

		result, err := provider.Completion(t.Context(), &llm.CompletionRequest{
			Model:    "gpt-4o",
			System:   "be terse",
			Messages: []llm.Message{llm.UserText("Hello")},
		})
		must.NoError(t, err)
		test.Eq(t, &llm.CompletionResponse{
			ID:         "chatcmpl-test",
			Model:      "gpt-4o-mini-2024-07-18",
			StopReason: llm.StopReasonEndTurn,
			Content:    []llm.Part{{Type: llm.PartText, Text: "Hello!"}},
			Usage:      &llm.Usage{InputTokens: 10, OutputTokens: 5, ReasoningTokens: 2, TotalTokens: 15},
		}, result)

		// Everything the request left unset stays off the wire.
		must.SliceLen(t, 1, server.requests())
		test.Eq(t, map[string]any{
			"model": "gpt-4o",
			"messages": []any{
				map[string]any{"role": "system", "content": "be terse"},
				map[string]any{"role": "user", "content": "Hello"},
			},
		}, server.requests()[0])

		obs.ObservedOperationWithData(t, map[string]any{
			"llm.model":         "gpt-4o",
			"llm.message_count": 1,
			"llm.tokens.total":  15,
			"llm.stop_reason":   "end_turn",
		})
	})

	T.Run("resolves the model from the config, then a built-in", func(t *testing.T) {
		t.Parallel()

		for configured, want := range map[string]string{"gpt-4o": "gpt-4o", "": fallbackModel} {
			server := newStubServer(t, replyJSON(http.StatusOK, completionJSON("stop", textJSON(""))))
			provider, obs := newRecordingProvider(t, &Config{APIKey: "test-key", BaseURL: server.url, DefaultModel: configured})

			_, err := provider.Completion(t.Context(), helloRequest())
			must.NoError(t, err)

			must.SliceLen(t, 1, server.requests())
			test.Eq(t, any(want), server.requests()[0]["model"])
			obs.ObservedOperationWithData(t, map[string]any{"llm.model": want})
		}
	})

	T.Run("with an unbuildable request", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyJSON(http.StatusOK, `{}`))
		provider, obs := server.provider(t)

		for _, req := range []*llm.CompletionRequest{nil, {}} {
			result, err := provider.Completion(t.Context(), req)
			must.ErrorIs(t, err, llm.ErrInvalidRequest)
			must.Nil(t, result)
		}

		// Rejected here rather than over the network.
		test.SliceEmpty(t, server.requests())
		must.SliceLen(t, 2, obs.Operations)
		test.SliceLen(t, 1, obs.Operations[0].Errors)
	})

	// The caller's own retry policy is the only one, so one call is one request
	// for every status the SDK would have retried on its own.
	T.Run("does not retry", func(t *testing.T) {
		t.Parallel()

		for _, status := range []int{
			http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests,
			http.StatusInternalServerError, http.StatusServiceUnavailable,
		} {
			server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
				if prior == 0 {
					replyJSON(status, `{"error":{"message":"no","type":"server_error","param":null,"code":null}}`)(w, r, prior)
					return
				}

				replyJSON(http.StatusOK, completionJSON("stop", textJSON("")))(w, r, prior)
			})
			provider, obs := server.provider(t)

			result, err := provider.Completion(t.Context(), helloRequest())
			test.Error(t, err, test.Sprintf("status %d", status))
			test.Nil(t, result)
			test.SliceLen(t, 1, server.requests(), test.Sprintf("status %d", status))

			op := obs.ObservedOperationWithData(t, map[string]any{"llm.model": fallbackModel})
			test.SliceLen(t, 1, op.Errors)
		}
	})

	T.Run("honors the configured timeout", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, func(_ http.ResponseWriter, r *http.Request, _ int) {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		})
		provider, _ := newRecordingProvider(t, &Config{
			APIKey:  "test-key",
			BaseURL: server.url,
			Timeout: config.Duration(100 * time.Millisecond),
		})

		start := time.Now()
		_, err := provider.Completion(t.Context(), helloRequest())
		elapsed := time.Since(start)

		must.ErrorIs(t, err, context.DeadlineExceeded)
		test.GreaterEq(t, 100*time.Millisecond, elapsed)
		test.Less(t, 5*time.Second, elapsed)
	})

	T.Run("reports a rate limit with its advice", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
			w.Header().Set("Retry-After", "12")
			replyJSON(http.StatusTooManyRequests, `{"error":{"message":"slow down","type":"requests","code":"rate_limit_exceeded"}}`)(w, r, prior)
		})
		provider, _ := server.provider(t)

		_, err := provider.Completion(t.Context(), helloRequest())
		must.ErrorIs(t, err, llm.ErrRateLimited)
		test.StrContains(t, err.Error(), "slow down")

		limit, ok := errors.AsType[*llm.RateLimitError](err)
		must.True(t, ok)
		test.EqOp(t, 12*time.Second, limit.RetryAfter)
	})
}

// collect drains a stream.
func collect(t *testing.T, stream llm.Stream) []llm.Event {
	t.Helper()

	var events []llm.Event
	for stream.Next() {
		events = append(events, stream.Current())
	}

	return events
}

func TestOpenAIProvider_Stream(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyChunks(
			deltaChunk(`{"role":"assistant","content":"","refusal":null}`),
			deltaChunk(`{"content":"Hel"}`),
			deltaChunk(`{"content":"lo"}`),
			finishChunk("stop"),
			usageChunk,
		))
		provider, obs := server.provider(t)

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)

		// The span covers the whole stream, so it is open until the stream ends.
		// Read straight off the observer, whose helpers fail on an open one.
		must.SliceLen(t, 1, obs.Operations)
		test.False(t, obs.Operations[0].Ended)

		test.Eq(t, []llm.Event{
			{Type: llm.EventTextDelta, Text: "Hel"},
			{Type: llm.EventTextDelta, Text: "lo"},
			{
				Type:       llm.EventDone,
				StopReason: llm.StopReasonEndTurn,
				Usage:      &llm.Usage{InputTokens: 3, OutputTokens: 2, ReasoningTokens: 1, TotalTokens: 5},
			},
		}, collect(t, stream))
		must.NoError(t, stream.Err())
		test.False(t, stream.Next())
		must.NoError(t, stream.Close())

		must.SliceLen(t, 1, server.requests())
		test.Eq(t, map[string]any{
			"model":          fallbackModel,
			"messages":       []any{map[string]any{"role": "user", "content": "Hi"}},
			"stream":         true,
			"stream_options": map[string]any{"include_usage": true},
		}, server.requests()[0])

		op := obs.ObservedOperationWithData(t, map[string]any{"llm.model": fallbackModel, "llm.tokens.total": 5})
		test.True(t, op.Ended)
		test.SliceEmpty(t, op.Errors)
	})

	T.Run("closed early", func(t *testing.T) {
		t.Parallel()

		released := make(chan struct{})
		server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
			replyPartially(deltaChunk(`{"content":"one"}`))(w, r, prior)
			test.NoError(t, http.NewResponseController(w).Flush())

			// Close has to hang up, or this handler never returns.
			<-r.Context().Done()
			close(released)
		})
		provider, obs := server.provider(t)

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)
		must.True(t, stream.Next())
		test.EqOp(t, "one", stream.Current().Text)

		must.NoError(t, stream.Close())
		must.NoError(t, stream.Close())
		test.False(t, stream.Next())
		test.NoError(t, stream.Err())

		select {
		case <-released:
		case <-time.After(5 * time.Second):
			t.Fatal("closing the stream did not release the request")
		}

		op := obs.ObservedOperationWithData(t, map[string]any{"llm.message_count": 1})
		test.SliceEmpty(t, op.Errors)
	})

	T.Run("refused before it starts, without a retry", func(t *testing.T) {
		t.Parallel()

		for status, want := range map[int]error{
			http.StatusBadRequest:          llm.ErrInvalidRequest,
			http.StatusInternalServerError: nil,
		} {
			server := newStubServer(t, replyJSON(status, `{"error":{"message":"no","type":"x","code":null}}`))
			provider, obs := server.provider(t)

			stream, err := provider.Stream(t.Context(), helloRequest())
			must.Error(t, err)
			must.Nil(t, stream)
			test.SliceLen(t, 1, server.requests())

			if want != nil {
				test.ErrorIs(t, err, want)
			}

			op := obs.ObservedOperationWithData(t, map[string]any{"llm.message_count": 1})
			test.True(t, op.Ended)
			must.SliceLen(t, 1, op.Errors)
		}
	})

	T.Run("failing after it starts", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyPartially(
			deltaChunk(`{"content":"one"}`),
			`{"error":{"message":"blocked","type":"invalid_request_error","code":"content_filter"}}`,
		))
		provider, obs := server.provider(t)

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)
		t.Cleanup(func() { must.NoError(t, stream.Close()) })

		test.Eq(t, []llm.Event{{Type: llm.EventTextDelta, Text: "one"}}, collect(t, stream))
		must.ErrorIs(t, stream.Err(), llm.ErrContentFiltered)
		test.False(t, stream.Next())

		op := obs.ObservedOperationWithData(t, map[string]any{"llm.message_count": 1})
		test.True(t, op.Ended)
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("cut short is a failure and not an end", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyPartially(
			deltaChunk(`{"content":"half an ans"}`),
			deltaChunk(`{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"lookup","arguments":"{\"q"}}]}`),
		))
		provider, _ := server.provider(t)

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)
		t.Cleanup(func() { must.NoError(t, stream.Close()) })

		test.Eq(t, []llm.Event{{Type: llm.EventTextDelta, Text: "half an ans"}}, collect(t, stream))
		must.ErrorIs(t, stream.Err(), io.ErrUnexpectedEOF)
	})

	T.Run("outlasts the configured timeout while it keeps producing", func(t *testing.T) {
		t.Parallel()

		const (
			timeout = time.Second
			chunks  = 8
		)

		server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
			for range chunks {
				time.Sleep(timeout / 5)
				replyPartially(deltaChunk(`{"content":"x"}`))(w, r, prior)
				test.NoError(t, http.NewResponseController(w).Flush())
			}

			replyChunks(finishChunk("stop"))(w, r, prior)
		})
		provider, _ := newRecordingProvider(t, &Config{
			APIKey: "test-key", BaseURL: server.url, Timeout: config.Duration(timeout),
		})

		start := time.Now()
		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)
		t.Cleanup(func() { must.NoError(t, stream.Close()) })

		test.SliceLen(t, chunks+1, collect(t, stream))
		must.NoError(t, stream.Err())
		test.Greater(t, timeout, time.Since(start))
	})

	T.Run("does not count the consumer's own time against the timeout", func(t *testing.T) {
		t.Parallel()

		const timeout = 250 * time.Millisecond

		read := make(chan struct{})
		server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
			replyPartially(deltaChunk(`{"content":"x"}`))(w, r, prior)
			test.NoError(t, http.NewResponseController(w).Flush())
			<-read
			replyChunks(finishChunk("stop"))(w, r, prior)
		})
		provider, _ := newRecordingProvider(t, &Config{
			APIKey: "test-key", BaseURL: server.url, Timeout: config.Duration(timeout),
		})

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)
		t.Cleanup(func() { must.NoError(t, stream.Close()) })

		must.True(t, stream.Next())
		time.Sleep(2 * timeout)
		close(read)

		must.True(t, stream.Next())
		test.EqOp(t, llm.EventDone, stream.Current().Type)
	})

	T.Run("times out when it stalls", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
			replyPartially(deltaChunk(`{"content":"one"}`))(w, r, prior)
			test.NoError(t, http.NewResponseController(w).Flush())
			<-r.Context().Done()
		})
		provider, obs := newRecordingProvider(t, &Config{
			APIKey: "test-key", BaseURL: server.url, Timeout: config.Duration(500 * time.Millisecond),
		})

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)
		t.Cleanup(func() { must.NoError(t, stream.Close()) })

		test.SliceLen(t, 1, collect(t, stream))
		must.ErrorIs(t, stream.Err(), context.DeadlineExceeded)
		test.SliceLen(t, 1, obs.ObservedOperationWithData(t, map[string]any{"llm.message_count": 1}).Errors)
	})

	T.Run("times out when it never starts", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, func(_ http.ResponseWriter, r *http.Request, _ int) {
			<-r.Context().Done()
		})
		provider, _ := newRecordingProvider(t, &Config{
			APIKey: "test-key", BaseURL: server.url, Timeout: config.Duration(200 * time.Millisecond),
		})

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.ErrorIs(t, err, context.DeadlineExceeded)
		must.Nil(t, stream)
	})

	T.Run("reports the caller's cancellation as that", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
			replyPartially(deltaChunk(`{"content":"one"}`))(w, r, prior)
			test.NoError(t, http.NewResponseController(w).Flush())
			<-r.Context().Done()
		})
		provider, _ := server.provider(t)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		stream, err := provider.Stream(ctx, helloRequest())
		must.NoError(t, err)
		t.Cleanup(func() { must.NoError(t, stream.Close()) })

		must.True(t, stream.Next())
		cancel()
		test.False(t, stream.Next())
		must.ErrorIs(t, stream.Err(), context.Canceled)
	})

	T.Run("with an unbuildable request", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyChunks())
		provider, obs := server.provider(t)

		for _, req := range []*llm.CompletionRequest{nil, {}} {
			stream, err := provider.Stream(t.Context(), req)
			must.ErrorIs(t, err, llm.ErrInvalidRequest)
			must.Nil(t, stream)
		}

		test.SliceEmpty(t, server.requests())
		must.SliceLen(t, 2, obs.Operations)
		test.True(t, obs.Operations[0].Ended)
	})
}

// countingCounter is a counter that keeps its total.
type countingCounter struct {
	noop.Int64Counter
	total atomic.Int64
}

func (c *countingCounter) Add(_ context.Context, n int64, _ ...metric.AddOption) {
	c.total.Add(n)
}

// Errors are a subset of requests on every path, or their ratio is not an error
// rate.
func TestOpenAIProvider_metrics(T *testing.T) {
	T.Parallel()

	refused := replyJSON(http.StatusInternalServerError, `{"error":{"message":"no"}}`)

	for title, tc := range map[string]struct {
		req     *llm.CompletionRequest
		respond func(http.ResponseWriter, *http.Request, int)
		errors  int64
	}{
		"invalid request": {req: &llm.CompletionRequest{}, respond: refused, errors: 1},
		"refused":         {req: helloRequest(), respond: refused, errors: 1},
		"broken stream":   {req: helloRequest(), respond: replyPartially(), errors: 1},
		"success":         {req: helloRequest(), respond: replyChunks(finishChunk("stop"))},
	} {
		T.Run("stream: "+title, func(t *testing.T) {
			t.Parallel()

			server := newStubServer(t, tc.respond)
			provider, _ := server.provider(t)

			requests, failures := &countingCounter{}, &countingCounter{}
			provider.instruments = metricstest.OperationSet(t, "x")
			provider.instruments.Requests = requests
			provider.instruments.Errors = failures

			if stream, err := provider.Stream(t.Context(), tc.req); err == nil {
				collect(t, stream)
				must.NoError(t, stream.Close())
			}

			test.EqOp(t, 1, requests.total.Load())
			test.EqOp(t, tc.errors, failures.total.Load())
		})
	}
}
