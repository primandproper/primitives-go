package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/primandproper/primitives-go/v3/llm"
	"github.com/primandproper/primitives-go/v3/pointer"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// wire renders a request the way the SDK sends it.
func wire(t *testing.T, req *llm.CompletionRequest, model string) map[string]any {
	t.Helper()

	params, err := messageParams(req, model)
	must.NoError(t, err)

	encoded, err := json.Marshal(params)
	must.NoError(t, err)

	var out map[string]any
	must.NoError(t, json.Unmarshal(encoded, &out))

	return out
}

func TestMessageParams(T *testing.T) {
	T.Parallel()

	T.Run("carries the scalar parameters", func(t *testing.T) {
		t.Parallel()

		req := helloRequest()
		req.Temperature = pointer.To(0.0)
		req.TopP = pointer.To(0.9)
		req.MaxTokens = pointer.To(512)
		req.StopSequences = []string{"STOP"}

		got := wire(t, req, "m")
		test.Eq(t, any(0.0), got["temperature"])
		test.Eq(t, any(0.9), got["top_p"])
		test.Eq(t, any(512.0), got["max_tokens"])
		test.Eq(t, any([]any{"STOP"}), got["stop_sequences"])
	})

	T.Run("answers a turn's tool calls in one message", func(t *testing.T) {
		t.Parallel()

		got := wire(t, &llm.CompletionRequest{Messages: []llm.Message{
			llm.ToolResultMessage(
				llm.ToolResult{ToolUseID: "a", Content: "fine"},
				llm.ToolResult{ToolUseID: "b", Content: "boom", IsError: true},
				llm.ToolResult{ToolUseID: "c"},
			),
		}}, "m")

		test.Eq(t, any([]any{map[string]any{"role": "user", "content": []any{
			map[string]any{
				"type": "tool_result", "tool_use_id": "a", "is_error": false,
				"content": []any{map[string]any{"type": "text", "text": "fine"}},
			},
			map[string]any{
				"type": "tool_result", "tool_use_id": "b", "is_error": true,
				"content": []any{map[string]any{"type": "text", "text": "boom"}},
			},
			map[string]any{"type": "tool_result", "tool_use_id": "c", "is_error": false},
		}}}), got["messages"])
	})

	T.Run("leaves out what an assistant turn cannot replay", func(t *testing.T) {
		t.Parallel()

		got := wire(t, &llm.CompletionRequest{Messages: []llm.Message{{
			Role: llm.RoleAssistant,
			Content: []llm.Part{
				{Type: llm.PartThinking, Text: "unsigned"},
				{Type: llm.PartText},
				{Type: llm.PartText, Text: "hello"},
				{Type: llm.PartToolUse, ToolUse: &llm.ToolUse{ID: "a", Name: "now"}},
			},
		}}}, "m")

		test.Eq(t, any([]any{map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "hello"},
			map[string]any{"type": "tool_use", "id": "a", "name": "now", "input": map[string]any{}},
		}}}), got["messages"])
	})

	T.Run("supplies a missing schema type without touching the caller's map", func(t *testing.T) {
		t.Parallel()

		schema := map[string]any{"additionalProperties": false}
		req := helloRequest()
		req.Tools = []llm.Tool{{Name: "a", Schema: schema}, {Name: "b"}}

		test.Eq(t, any([]any{
			map[string]any{"name": "a", "input_schema": map[string]any{"type": "object", "additionalProperties": false}},
			map[string]any{"name": "b", "input_schema": map[string]any{"type": "object"}},
		}), wire(t, req, "m")["tools"])
		test.MapLen(t, 1, schema)
	})

	T.Run("translates the tool choice", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			choice   *llm.ToolChoice
			parallel *bool
			want     any
		}{
			{want: nil},
			{choice: &llm.ToolChoice{Mode: llm.ToolChoiceAuto}, want: map[string]any{"type": "auto"}},
			{choice: &llm.ToolChoice{Mode: llm.ToolChoiceRequired}, want: map[string]any{"type": "any"}},
			{choice: &llm.ToolChoice{Mode: llm.ToolChoiceNone}, want: map[string]any{"type": "none"}},
			{
				choice:   &llm.ToolChoice{Mode: llm.ToolChoiceSpecific, Name: "a"},
				parallel: pointer.To(true),
				want:     map[string]any{"type": "tool", "name": "a", "disable_parallel_tool_use": false},
			},
			{parallel: pointer.To(false), want: map[string]any{"type": "auto", "disable_parallel_tool_use": true}},
		} {
			req := helloRequest()
			req.Tools = []llm.Tool{{Name: "a"}}
			req.ToolChoice = tc.choice
			req.ParallelToolCalls = tc.parallel

			test.Eq(t, tc.want, wire(t, req, "m")["tool_choice"])
		}
	})

	T.Run("translates the reasoning effort", func(t *testing.T) {
		t.Parallel()

		adaptive := map[string]any{"type": "adaptive", "display": "summarized"}

		for _, tc := range []struct {
			thinking  any
			output    any
			maxTokens *int
			effort    llm.ReasoningEffort
			model     string
			wantMax   float64
		}{
			{model: "claude-sonnet-5", wantMax: 4096},
			{model: "claude-sonnet-5", effort: llm.ReasoningEffortNone, thinking: map[string]any{"type": "disabled"}, wantMax: 4096},
			{model: "claude-sonnet-5", effort: llm.ReasoningEffortLow, thinking: adaptive, output: map[string]any{"effort": "low"}, wantMax: 4096},
			{model: "claude-opus-4-6", effort: llm.ReasoningEffortMedium, thinking: adaptive, output: map[string]any{"effort": "medium"}, wantMax: 8192},
			{model: "claude-sonnet-5", effort: llm.ReasoningEffortAuto, thinking: adaptive, wantMax: 32768},
			{
				// The caller's own limit stands.
				model: "claude-sonnet-5", effort: llm.ReasoningEffortHigh, maxTokens: pointer.To(100),
				thinking: adaptive, output: map[string]any{"effort": "high"}, wantMax: 100,
			},
			{
				// Except where the API would reject it as smaller than the budget.
				model: "claude-haiku-4-5", effort: llm.ReasoningEffortMedium, maxTokens: pointer.To(100),
				thinking: map[string]any{"type": "enabled", "budget_tokens": 4096.0}, wantMax: 8192,
			},
			{model: "claude-sonnet-4", effort: llm.ReasoningEffortLow, thinking: map[string]any{"type": "enabled", "budget_tokens": 1024.0}, wantMax: 4096},
			{model: "claude-haiku-4-5", effort: llm.ReasoningEffortAuto, wantMax: 4096},
		} {
			req := helloRequest()
			req.ReasoningEffort = tc.effort
			req.MaxTokens = tc.maxTokens

			got := wire(t, req, tc.model)
			test.Eq(t, tc.thinking, got["thinking"], test.Sprintf("%s %q", tc.model, tc.effort))
			test.Eq(t, tc.output, got["output_config"], test.Sprintf("%s %q", tc.model, tc.effort))
			test.Eq(t, any(tc.wantMax), got["max_tokens"], test.Sprintf("%s %q", tc.model, tc.effort))
		}
	})

	T.Run("refuses a malformed request", func(t *testing.T) {
		t.Parallel()

		with := func(change func(*llm.CompletionRequest)) *llm.CompletionRequest {
			req := helloRequest()
			change(req)

			return req
		}
		turn := func(role llm.Role, parts ...llm.Part) *llm.CompletionRequest {
			return &llm.CompletionRequest{Messages: []llm.Message{{Role: role, Content: parts}}}
		}
		image := func(img *llm.Image) *llm.CompletionRequest {
			return turn(llm.RoleUser, llm.Part{Type: llm.PartImage, Image: img})
		}

		for name, req := range map[string]*llm.CompletionRequest{
			"nil":                  nil,
			"no messages":          {},
			"unknown role":         turn("system", llm.Part{Type: llm.PartText, Text: "x"}),
			"empty message":        turn(llm.RoleUser),
			"user tool use":        turn(llm.RoleUser, llm.Part{Type: llm.PartToolUse}),
			"assistant image":      turn(llm.RoleAssistant, llm.Part{Type: llm.PartImage}),
			"tool text":            turn(llm.RoleTool, llm.Part{Type: llm.PartText, Text: "x"}),
			"nil tool result":      turn(llm.RoleTool, llm.Part{Type: llm.PartToolResult}),
			"nil tool use":         turn(llm.RoleAssistant, llm.Part{Type: llm.PartToolUse}),
			"truncated tool input": turn(llm.RoleAssistant, llm.Part{Type: llm.PartToolUse, ToolUse: &llm.ToolUse{Input: json.RawMessage(`{"q`)}}),
			"null tool input":      turn(llm.RoleAssistant, llm.Part{Type: llm.PartToolUse, ToolUse: &llm.ToolUse{Input: json.RawMessage(`null`)}}),
			"empty redacted":       turn(llm.RoleAssistant, llm.Part{Type: llm.PartRedactedThinking}),
			"nil image":            image(nil),
			"empty image":          image(&llm.Image{}),
			"untyped image":        image(&llm.Image{Data: []byte("x")}),
			"unencoded data URI":   image(&llm.Image{URL: "data:image/png,x"}),
			"nameless tool":        with(func(r *llm.CompletionRequest) { r.Tools = []llm.Tool{{}} }),
			"nameless tool choice": with(func(r *llm.CompletionRequest) { r.ToolChoice = &llm.ToolChoice{Mode: llm.ToolChoiceSpecific} }),
			"empty tool choice":    with(func(r *llm.CompletionRequest) { r.ToolChoice = &llm.ToolChoice{} }),
			"schemaless format":    with(func(r *llm.CompletionRequest) { r.ResponseFormat = &llm.ResponseFormat{Name: "x"} }),
			"unknown reasoning":    with(func(r *llm.CompletionRequest) { r.ReasoningEffort = "extreme" }),
		} {
			_, err := messageParams(req, "m")
			test.ErrorIs(t, err, llm.ErrInvalidRequest, test.Sprint(name))
		}
	})
}
