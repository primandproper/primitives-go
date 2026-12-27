package openai

import (
	"encoding/json"
	"testing"

	"github.com/primandproper/primitives-go/v3/llm"
	"github.com/primandproper/primitives-go/v3/pointer"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// wire renders a request the way the SDK sends it.
func wire(t *testing.T, req *llm.CompletionRequest) map[string]any {
	t.Helper()

	params, err := completionParams(req, "m")
	must.NoError(t, err)

	encoded, err := json.Marshal(params)
	must.NoError(t, err)

	var out map[string]any
	must.NoError(t, json.Unmarshal(encoded, &out))

	return out
}

func TestCompletionParams(T *testing.T) {
	T.Parallel()

	T.Run("carries the scalar parameters", func(t *testing.T) {
		t.Parallel()

		req := helloRequest()
		req.Temperature = pointer.To(0.0)
		req.TopP = pointer.To(0.9)
		req.MaxTokens = pointer.To(512)
		req.Seed = pointer.To(0)
		req.ParallelToolCalls = pointer.To(false)
		req.StopSequences = []string{"STOP"}

		test.Eq(t, map[string]any{
			"model":                 "m",
			"messages":              []any{map[string]any{"role": "user", "content": "Hi"}},
			"temperature":           0.0,
			"top_p":                 0.9,
			"max_completion_tokens": 512.0,
			"seed":                  0.0,
			"parallel_tool_calls":   false,
			"stop":                  []any{"STOP"},
		}, wire(t, req))
	})

	T.Run("names a reasoning effort only where OpenAI has one", func(t *testing.T) {
		t.Parallel()

		for effort, want := range map[llm.ReasoningEffort]any{
			"":                        nil,
			llm.ReasoningEffortNone:   nil,
			llm.ReasoningEffortAuto:   nil,
			llm.ReasoningEffortLow:    "low",
			llm.ReasoningEffortMedium: "medium",
			llm.ReasoningEffortHigh:   "high",
		} {
			req := helloRequest()
			req.ReasoningEffort = effort
			test.Eq(t, want, wire(t, req)["reasoning_effort"], test.Sprintf("%q", effort))
		}
	})

	T.Run("replays a tool loop", func(t *testing.T) {
		t.Parallel()

		got := wire(t, &llm.CompletionRequest{Messages: []llm.Message{
			{Role: llm.RoleAssistant, Content: []llm.Part{
				{Type: llm.PartThinking, Text: "hmm", Signature: "sig"},
				{Type: llm.PartRedactedThinking, Signature: "encrypted"},
				{Type: llm.PartText, Text: "check"},
				{Type: llm.PartText, Text: "ing"},
				{Type: llm.PartToolUse, ToolUse: &llm.ToolUse{ID: "a", Name: "lookup", Input: json.RawMessage(`{"q":"x"}`)}},
				{Type: llm.PartToolUse, ToolUse: &llm.ToolUse{ID: "b", Name: "now"}},
			}},
			llm.ToolResultMessage(
				llm.ToolResult{ToolUseID: "a", Content: "fine"},
				llm.ToolResult{ToolUseID: "b", Content: "boom", IsError: true},
			),
		}})

		test.Eq(t, any([]any{
			map[string]any{"role": "assistant", "content": "checking", "tool_calls": []any{
				map[string]any{"id": "a", "type": "function", "function": map[string]any{"name": "lookup", "arguments": `{"q":"x"}`}},
				map[string]any{"id": "b", "type": "function", "function": map[string]any{"name": "now", "arguments": `{}`}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "a", "content": "fine"},
			map[string]any{"role": "tool", "tool_call_id": "b", "content": "error: boom"},
		}), got["messages"])
	})

	T.Run("translates every tool choice", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			want   any
			choice llm.ToolChoice
		}{
			{choice: llm.ToolChoice{Mode: llm.ToolChoiceAuto}, want: "auto"},
			{choice: llm.ToolChoice{Mode: llm.ToolChoiceRequired}, want: "required"},
			{choice: llm.ToolChoice{Mode: llm.ToolChoiceNone}, want: "none"},
			{
				choice: llm.ToolChoice{Mode: llm.ToolChoiceSpecific, Name: "lookup"},
				want:   map[string]any{"type": "function", "function": map[string]any{"name": "lookup"}},
			},
		} {
			req := helloRequest()
			req.ToolChoice = &tc.choice
			test.Eq(t, tc.want, wire(t, req)["tool_choice"])
		}
	})

	T.Run("rejects what cannot be sent", func(t *testing.T) {
		t.Parallel()

		withPart := func(role llm.Role, part llm.Part) *llm.CompletionRequest {
			return &llm.CompletionRequest{Messages: []llm.Message{{Role: role, Content: []llm.Part{part}}}}
		}
		with := func(change func(*llm.CompletionRequest)) *llm.CompletionRequest {
			req := helloRequest()
			change(req)

			return req
		}

		for title, req := range map[string]*llm.CompletionRequest{
			"nil":                       nil,
			"no messages":               {},
			"unknown role":              withPart("system", llm.Part{Type: llm.PartText}),
			"user tool use":             withPart(llm.RoleUser, llm.Part{Type: llm.PartToolUse}),
			"assistant image":           withPart(llm.RoleAssistant, llm.Part{Type: llm.PartImage}),
			"assistant empty tool use":  withPart(llm.RoleAssistant, llm.Part{Type: llm.PartToolUse}),
			"tool text":                 withPart(llm.RoleTool, llm.Part{Type: llm.PartText}),
			"tool empty result":         withPart(llm.RoleTool, llm.Part{Type: llm.PartToolResult}),
			"no image":                  withPart(llm.RoleUser, llm.Part{Type: llm.PartImage}),
			"empty image":               withPart(llm.RoleUser, llm.Part{Type: llm.PartImage, Image: &llm.Image{}}),
			"image without media type":  withPart(llm.RoleUser, llm.Part{Type: llm.PartImage, Image: &llm.Image{Data: []byte("x")}}),
			"nameless tool":             with(func(r *llm.CompletionRequest) { r.Tools = []llm.Tool{{}} }),
			"nameless specific choice":  with(func(r *llm.CompletionRequest) { r.ToolChoice = &llm.ToolChoice{Mode: llm.ToolChoiceSpecific} }),
			"modeless choice":           with(func(r *llm.CompletionRequest) { r.ToolChoice = &llm.ToolChoice{} }),
			"response format, no name":  with(func(r *llm.CompletionRequest) { r.ResponseFormat = &llm.ResponseFormat{Schema: map[string]any{"a": 1}} }),
			"response format, no shape": with(func(r *llm.CompletionRequest) { r.ResponseFormat = &llm.ResponseFormat{Name: "x"} }),
		} {
			_, err := completionParams(req, "m")
			test.ErrorIs(t, err, llm.ErrInvalidRequest, test.Sprint(title))
		}
	})
}
