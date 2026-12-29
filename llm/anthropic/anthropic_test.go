package anthropic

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

// stubServer stands in for the Messages API. It records every request body and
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
		test.EqOp(t, "/v1/messages", r.URL.Path)
		test.EqOp(t, http.MethodPost, r.Method)
		test.EqOp(t, "test-key", r.Header.Get("X-Api-Key"))

		var body map[string]any
		test.NoError(t, json.NewDecoder(r.Body).Decode(&body))

		s.mu.Lock()
		prior := len(s.bodies)
		s.bodies = append(s.bodies, body)
		s.mu.Unlock()

		s.respond(w, r, prior)
	}))
	t.Cleanup(ts.Close)
	s.url = ts.URL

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

// replyEvents answers every request with a server-sent event stream. Each event
// is named by its own type field, as the API's are.
func replyEvents(events ...string) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "text/event-stream")

		for _, event := range events {
			var typed struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal([]byte(event), &typed); err != nil {
				panic(err)
			}

			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typed.Type, event)
		}
	}
}

// messageJSON is a Messages API response with the given content blocks.
func messageJSON(stopReason, blocks string) string {
	return fmt.Sprintf(`{"id":"msg-test","type":"message","role":"assistant","model":"claude-sonnet-5",
		"content":%s,"stop_reason":%q,"usage":{"input_tokens":10,"output_tokens":5}}`, blocks, stopReason)
}

const (
	messageStart = `{"type":"message_start","message":{"id":"msg-test","type":"message","role":"assistant","content":[],"usage":{"input_tokens":3,"output_tokens":1}}}`
	blockStop    = `{"type":"content_block_stop","index":0}`
	messageStop  = `{"type":"message_stop"}`
)

func messageDelta(stopReason string) string {
	return fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"output_tokens":2}}`, stopReason)
}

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

	T.Run("with base URL", func(t *testing.T) {
		t.Parallel()

		provider, err := NewProvider(
			&Config{
				APIKey:       "test-key",
				BaseURL:      "https://custom.example.com",
				DefaultModel: "claude-sonnet-4",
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

func TestAnthropicProvider_Name(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		provider, err := NewProvider(&Config{APIKey: "test-key"})
		must.NoError(t, err)

		// The vendor, not the component: callers persist this alongside stored
		// completions, so it must not drift with the metric name.
		test.EqOp(t, "anthropic", provider.Name())
	})
}

// TestAnthropicProvider_Capabilities pins the report and, for each capability in
// it, that a request using the feature carries it to the API and the answer
// comes back.
func TestAnthropicProvider_Capabilities(T *testing.T) {
	T.Parallel()

	T.Run("reports what the subtests below demonstrate", func(t *testing.T) {
		t.Parallel()

		provider, err := NewProvider(&Config{APIKey: "test-key"})
		must.NoError(t, err)

		test.Eq(t, llm.Capabilities{
			Streaming:        true,
			Tools:            true,
			Images:           true,
			Reasoning:        true,
			StructuredOutput: true,
		}, provider.Capabilities())
	})

	T.Run("structured output", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyJSON(http.StatusOK, messageJSON("end_turn", `[{"type":"text","text":"{\"city\":\"Paris\"}"}]`)))
		provider, _ := server.provider(t)

		schema := map[string]any{
			"type":                 "object",
			"properties":           map[string]any{"city": map[string]any{"type": "string"}},
			"required":             []any{"city"},
			"additionalProperties": false,
		}

		req := helloRequest()
		req.ResponseFormat = &llm.ResponseFormat{Name: "answer", Strict: true, Schema: schema}

		result, err := provider.Completion(t.Context(), req)
		must.NoError(t, err)
		test.EqOp(t, `{"city":"Paris"}`, result.Text())

		must.SliceLen(t, 1, server.requests())
		test.Eq(t, any(map[string]any{
			"format": map[string]any{"type": "json_schema", "schema": schema},
		}), server.requests()[0]["output_config"])
	})

	T.Run("tools, with their schemas whole", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyJSON(http.StatusOK,
			messageJSON("tool_use", `[{"type":"tool_use","id":"toolu_1","name":"lookup","input":{"q":"x"}}]`)))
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
				"where": map[string]any{"oneOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
			},
			"required":             []any{"unit"},
			"additionalProperties": false,
		}

		req := helloRequest()
		req.Tools = []llm.Tool{{Name: "lookup", Description: "looks things up", Schema: schema}}

		result, err := provider.Completion(t.Context(), req)
		must.NoError(t, err)

		must.SliceLen(t, 1, server.requests())
		test.Eq(t, any([]any{map[string]any{
			"name":         "lookup",
			"description":  "looks things up",
			"input_schema": schema,
		}}), server.requests()[0]["tools"])

		test.EqOp(t, llm.StopReasonToolUse, result.StopReason)
		must.SliceLen(t, 1, result.ToolUses())
		test.Eq(t, llm.ToolUse{ID: "toolu_1", Name: "lookup", Input: json.RawMessage(`{"q":"x"}`)}, result.ToolUses()[0])
	})

	T.Run("images", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyJSON(http.StatusOK, messageJSON("end_turn", `[{"type":"text","text":"a cat"}]`)))
		provider, _ := server.provider(t)

		_, err := provider.Completion(t.Context(), &llm.CompletionRequest{Messages: []llm.Message{{
			Role: llm.RoleUser,
			Content: []llm.Part{
				{Type: llm.PartImage, Image: &llm.Image{Data: []byte("bytes"), MediaType: "image/png"}},
				{Type: llm.PartText, Text: "what is this?"},
				{Type: llm.PartImage, Image: &llm.Image{URL: "https://example.com/cat.png"}},
				{Type: llm.PartImage, Image: &llm.Image{URL: "data:image/gif;base64,Ynl0ZXM="}},
			},
		}}})
		must.NoError(t, err)

		must.SliceLen(t, 1, server.requests())
		test.Eq(t, any([]any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "Ynl0ZXM="}},
			map[string]any{"type": "text", "text": "what is this?"},
			map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": "https://example.com/cat.png"}},
			map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/gif", "data": "Ynl0ZXM="}},
		}}}), server.requests()[0]["messages"])
	})

	T.Run("reasoning, replayed with its signatures", func(t *testing.T) {
		t.Parallel()

		blocks := `[
			{"type":"thinking","thinking":"let me check","signature":"sig-1"},
			{"type":"thinking","thinking":"","signature":"sig-2"},
			{"type":"redacted_thinking","data":"encrypted"},
			{"type":"text","text":"checking"},
			{"type":"tool_use","id":"toolu_1","name":"lookup","input":{"q":"x"}}
		]`

		server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
			if prior == 0 {
				replyJSON(http.StatusOK, messageJSON("tool_use", blocks))(w, r, prior)
				return
			}

			replyJSON(http.StatusOK, messageJSON("end_turn", `[{"type":"text","text":"done"}]`))(w, r, prior)
		})
		provider, _ := server.provider(t)

		req := helloRequest()
		req.ReasoningEffort = llm.ReasoningEffortMedium
		req.Tools = []llm.Tool{{Name: "lookup"}}

		resp, err := provider.Completion(t.Context(), req)
		must.NoError(t, err)

		must.SliceLen(t, 5, resp.Content)
		test.Eq(t, llm.Part{Type: llm.PartThinking, Text: "let me check", Signature: "sig-1"}, resp.Content[0])
		test.Eq(t, llm.Part{Type: llm.PartThinking, Signature: "sig-2"}, resp.Content[1])
		test.Eq(t, llm.Part{Type: llm.PartRedactedThinking, Signature: "encrypted"}, resp.Content[2])

		// The loop exactly as llm's package documentation tells callers to write it.
		req.Messages = append(req.Messages,
			llm.Message{Role: llm.RoleAssistant, Content: resp.Content},
			llm.ToolResultMessage(llm.ToolResult{ToolUseID: "toolu_1", Content: "found"}),
		)

		_, err = provider.Completion(t.Context(), req)
		must.NoError(t, err)

		must.SliceLen(t, 2, server.requests())
		second := server.requests()[1]
		test.Eq(t, any(map[string]any{"type": "adaptive", "display": "summarized"}), second["thinking"])
		test.Eq(t, any(map[string]any{"effort": "medium"}), second["output_config"])

		messages, ok := second["messages"].([]any)
		must.True(t, ok)
		must.SliceLen(t, 3, messages)

		var want any
		must.NoError(t, json.Unmarshal([]byte(blocks), &want))
		test.Eq(t, any(map[string]any{"role": "assistant", "content": want}), messages[1])
	})
}

func TestAnthropicProvider_Completion(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyJSON(http.StatusOK, messageJSON("end_turn", `[{"type":"text","text":"Hello!"}]`)))
		provider, obs := server.provider(t)

		result, err := provider.Completion(t.Context(), &llm.CompletionRequest{
			Model:    "claude-opus-5",
			System:   "be terse",
			Messages: []llm.Message{llm.UserText("Hello")},
		})
		must.NoError(t, err)
		test.EqOp(t, "Hello!", result.Text())
		test.EqOp(t, "msg-test", result.ID)
		test.EqOp(t, "claude-sonnet-5", result.Model)
		test.EqOp(t, llm.StopReasonEndTurn, result.StopReason)
		test.Eq(t, &llm.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}, result.Usage)

		// Everything the request left unset stays off the wire.
		must.SliceLen(t, 1, server.requests())
		test.Eq(t, map[string]any{
			"model":      "claude-opus-5",
			"max_tokens": float64(defaultMaxTokens),
			"system":     []any{map[string]any{"type": "text", "text": "be terse"}},
			"messages": []any{map[string]any{
				"role":    "user",
				"content": []any{map[string]any{"type": "text", "text": "Hello"}},
			}},
		}, server.requests()[0])

		obs.ObservedOperationWithData(t, map[string]any{
			"llm.model":         "claude-opus-5",
			"llm.message_count": 1,
			"llm.tokens.total":  15,
			"llm.stop_reason":   "end_turn",
		})
	})

	T.Run("resolves the model from the config, then a built-in", func(t *testing.T) {
		t.Parallel()

		for configured, want := range map[string]string{"claude-opus-5": "claude-opus-5", "": fallbackModel} {
			server := newStubServer(t, replyJSON(http.StatusOK, messageJSON("end_turn", `[]`)))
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

		result, err := provider.Completion(t.Context(), &llm.CompletionRequest{})
		must.ErrorIs(t, err, llm.ErrInvalidRequest)
		must.Nil(t, result)

		// Rejected here rather than over the network.
		test.SliceEmpty(t, server.requests())

		op := obs.ObservedOperationWithData(t, map[string]any{"llm.message_count": 0})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("with a nil request", func(t *testing.T) {
		t.Parallel()

		provider, _ := newRecordingProvider(t, &Config{APIKey: "test-key"})

		result, err := provider.Completion(t.Context(), nil)
		must.ErrorIs(t, err, llm.ErrInvalidRequest)
		must.Nil(t, result)
	})

	// The caller's own retry policy is the only one, so one call is one request
	// for every status the SDK would have retried on its own.
	T.Run("does not retry", func(t *testing.T) {
		t.Parallel()

		for _, status := range []int{
			http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests, http.StatusInternalServerError, 529,
		} {
			server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
				if prior == 0 {
					replyJSON(status, `{"type":"error","error":{"type":"api_error","message":"no"}}`)(w, r, prior)
					return
				}

				replyJSON(http.StatusOK, messageJSON("end_turn", `[]`))(w, r, prior)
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

	// The SDK refuses a non-streaming request it guesses will take over ten
	// minutes, unless it is told how long to wait.
	T.Run("sends a request with a large max_tokens", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyJSON(http.StatusOK, messageJSON("end_turn", `[]`)))
		provider, _ := server.provider(t)

		req := helloRequest()
		req.ReasoningEffort = llm.ReasoningEffortHigh

		_, err := provider.Completion(t.Context(), req)
		must.NoError(t, err)
		must.SliceLen(t, 1, server.requests())
		test.Eq(t, any(float64(32768)), server.requests()[0]["max_tokens"])
	})

	T.Run("reports a rate limit with its advice", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
			w.Header().Set("Retry-After", "12")
			replyJSON(http.StatusTooManyRequests, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)(w, r, prior)
		})
		provider, _ := server.provider(t)

		_, err := provider.Completion(t.Context(), helloRequest())
		must.ErrorIs(t, err, llm.ErrRateLimited)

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

func TestAnthropicProvider_Stream(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyEvents(
			messageStart,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"ping"}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`,
			blockStop,
			messageDelta("stop_sequence"),
			messageStop,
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
				StopReason: llm.StopReasonStopSequence,
				Usage:      &llm.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5},
			},
		}, collect(t, stream))
		must.NoError(t, stream.Err())
		test.False(t, stream.Next())
		must.NoError(t, stream.Close())

		must.SliceLen(t, 1, server.requests())
		test.Eq(t, any(true), server.requests()[0]["stream"])

		op := obs.ObservedOperationWithData(t, map[string]any{"llm.model": fallbackModel, "llm.tokens.total": 5})
		test.True(t, op.Ended)
		test.SliceEmpty(t, op.Errors)
	})

	T.Run("yields whole tool calls and signed reasoning, in order", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyEvents(
			messageStart,
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"let me "}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"check"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}`,
			blockStop,
			`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"encrypted"}}`,
			blockStop,
			`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}}`,
			`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"q\""}}`,
			`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":":\"x\"}"}}`,
			blockStop,
			`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"toolu_2","name":"now","input":{}}}`,
			blockStop,
			messageDelta("tool_use"),
			messageStop,
		))
		provider, _ := server.provider(t)

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)
		t.Cleanup(func() { must.NoError(t, stream.Close()) })

		test.Eq(t, []llm.Event{
			{Type: llm.EventThinkingDelta, Text: "let me "},
			{Type: llm.EventThinkingDelta, Text: "check"},
			{Type: llm.EventThinkingDelta, Signature: "sig-1"},
			{Type: llm.EventRedactedThinking, Signature: "encrypted"},
			{Type: llm.EventToolUse, ToolUse: &llm.ToolUse{ID: "toolu_1", Name: "lookup", Input: json.RawMessage(`{"q":"x"}`)}},
			{Type: llm.EventToolUse, ToolUse: &llm.ToolUse{ID: "toolu_2", Name: "now", Input: json.RawMessage(`{}`)}},
			{
				Type:       llm.EventDone,
				StopReason: llm.StopReasonToolUse,
				Usage:      &llm.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5},
			},
		}, collect(t, stream))
		must.NoError(t, stream.Err())
	})

	T.Run("closed early", func(t *testing.T) {
		t.Parallel()

		released := make(chan struct{})
		server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
			replyEvents(
				messageStart,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"one"}}`,
			)(w, r, prior)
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

		server := newStubServer(t, replyJSON(http.StatusBadRequest,
			`{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 9 tokens > 8 maximum"}}`))
		provider, obs := server.provider(t)

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.ErrorIs(t, err, llm.ErrContextTooLong)
		must.Nil(t, stream)
		test.SliceLen(t, 1, server.requests())

		op := obs.ObservedOperationWithData(t, map[string]any{"llm.message_count": 1})
		test.True(t, op.Ended)
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("failing after it starts", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyEvents(
			messageStart,
			`{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`,
		))
		provider, obs := server.provider(t)

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)
		t.Cleanup(func() { must.NoError(t, stream.Close()) })

		test.SliceEmpty(t, collect(t, stream))
		must.ErrorIs(t, stream.Err(), llm.ErrRateLimited)

		op := obs.ObservedOperationWithData(t, map[string]any{"llm.message_count": 1})
		test.True(t, op.Ended)
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("cut short is a failure and not an end", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyEvents(
			messageStart,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"half an ans"}}`,
		))
		provider, _ := server.provider(t)

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)
		t.Cleanup(func() { must.NoError(t, stream.Close()) })

		test.Eq(t, []llm.Event{{Type: llm.EventTextDelta, Text: "half an ans"}}, collect(t, stream))
		must.ErrorIs(t, stream.Err(), io.ErrUnexpectedEOF)
	})

	T.Run("honors the configured timeout", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, func(w http.ResponseWriter, r *http.Request, prior int) {
			replyEvents(messageStart)(w, r, prior)
			test.NoError(t, http.NewResponseController(w).Flush())
			<-r.Context().Done()
		})
		provider, _ := newRecordingProvider(t, &Config{
			APIKey:  "test-key",
			BaseURL: server.url,
			Timeout: config.Duration(500 * time.Millisecond),
		})

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)
		t.Cleanup(func() { must.NoError(t, stream.Close()) })

		test.SliceEmpty(t, collect(t, stream))
		must.ErrorIs(t, stream.Err(), context.DeadlineExceeded)
	})

	T.Run("with an unbuildable request", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyEvents())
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
func TestAnthropicProvider_metrics(T *testing.T) {
	T.Parallel()

	refused := replyJSON(http.StatusInternalServerError, `{"type":"error","error":{"type":"api_error","message":"no"}}`)

	for title, tc := range map[string]struct {
		req     *llm.CompletionRequest
		respond func(http.ResponseWriter, *http.Request, int)
		errors  int64
	}{
		"invalid request": {req: &llm.CompletionRequest{}, respond: refused, errors: 1},
		"refused":         {req: helloRequest(), respond: refused, errors: 1},
		"broken stream":   {req: helloRequest(), respond: replyEvents(messageStart), errors: 1},
		"success":         {req: helloRequest(), respond: replyEvents(messageStart, messageDelta("end_turn"), messageStop)},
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
