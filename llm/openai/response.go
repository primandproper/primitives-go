package openai

import (
	"encoding/json"

	"github.com/primandproper/primitives-go/v3/llm"

	openaisdk "github.com/openai/openai-go"
)

// response translates a completion. OpenAI keeps text and tool calls in separate
// fields, so they come back in that order whatever order the model produced them
// in.
//
// Only the first choice is read, since nothing in llm asks for more than one.
func response(resp *openaisdk.ChatCompletion) *llm.CompletionResponse {
	out := &llm.CompletionResponse{ID: resp.ID, Model: resp.Model}

	if resp.JSON.Usage.Valid() {
		out.Usage = usage(&resp.Usage)
	}

	if len(resp.Choices) == 0 {
		return out
	}

	choice := &resp.Choices[0]
	msg := &choice.Message

	out.StopReason = stopReason(choice.FinishReason, len(msg.ToolCalls) > 0, msg.Refusal != "")

	for _, text := range []string{msg.Content, msg.Refusal} {
		if text != "" {
			out.Content = append(out.Content, llm.Part{Type: llm.PartText, Text: text})
		}
	}

	for i := range msg.ToolCalls {
		call := &msg.ToolCalls[i]
		out.Content = append(out.Content, llm.Part{
			Type:    llm.PartToolUse,
			ToolUse: toolUse(call.ID, call.Function.Name, call.Function.Arguments),
		})
	}

	return out
}

// toolUse builds a tool call, giving one with no arguments the empty object the
// model meant by it.
func toolUse(id, toolName, input string) *llm.ToolUse {
	if input == "" {
		input = "{}"
	}

	return &llm.ToolUse{ID: id, Name: toolName, Input: json.RawMessage(input)}
}

// usage translates token accounting.
func usage(u *openaisdk.CompletionUsage) *llm.Usage {
	return &llm.Usage{
		InputTokens:     int(u.PromptTokens),
		OutputTokens:    int(u.CompletionTokens),
		ReasoningTokens: int(u.CompletionTokensDetails.ReasoningTokens),
		TotalTokens:     int(u.TotalTokens),
	}
}

// stopReason translates why generation ended.
//
// The finish reason alone is not enough. OpenAI says "stop" for a response that
// refused, and for one whose tool call was forced by the request's tool choice.
func stopReason(reason string, calledTools, refused bool) llm.StopReason {
	switch {
	case reason == "length":
		return llm.StopReasonMaxTokens
	case reason == "content_filter", refused:
		return llm.StopReasonContentFilter
	case reason == "tool_calls", calledTools:
		return llm.StopReasonToolUse
	default:
		return llm.StopReasonEndTurn
	}
}
