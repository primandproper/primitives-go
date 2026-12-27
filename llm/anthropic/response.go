package anthropic

import (
	"encoding/json"

	"github.com/primandproper/primitives-go/v3/llm"

	anthropicsdk "github.com/anthropics/anthropic-sdk-go"
)

// The content block types this provider can receive. The rest belong to server
// tools, which nothing in llm's vocabulary can ask for.
const (
	blockText             = "text"
	blockThinking         = "thinking"
	blockRedactedThinking = "redacted_thinking"
	blockToolUse          = "tool_use"
)

// response translates a completed message, keeping its blocks in order.
func response(msg *anthropicsdk.Message) *llm.CompletionResponse {
	if msg == nil {
		return &llm.CompletionResponse{}
	}

	out := &llm.CompletionResponse{
		ID:         msg.ID,
		Model:      msg.Model,
		StopReason: stopReason(msg.StopReason),
		Usage:      usage(msg.Usage.InputTokens, msg.Usage.OutputTokens),
	}

	for i := range msg.Content {
		block := &msg.Content[i]

		switch block.Type {
		case blockText:
			if block.Text != "" {
				out.Content = append(out.Content, llm.Part{Type: llm.PartText, Text: block.Text})
			}
		case blockThinking:
			// Kept even with no text: the signature alone has to be replayed.
			out.Content = append(out.Content, llm.Part{
				Type:      llm.PartThinking,
				Text:      block.Thinking,
				Signature: block.Signature,
			})
		case blockRedactedThinking:
			out.Content = append(out.Content, llm.Part{Type: llm.PartRedactedThinking, Signature: block.Data})
		case blockToolUse:
			out.Content = append(out.Content, llm.Part{
				Type:    llm.PartToolUse,
				ToolUse: toolUse(block.ID, block.Name, string(block.Input)),
			})
		}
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

// usage translates token accounting. Anthropic reports no total of its own.
func usage(input, output int64) *llm.Usage {
	return &llm.Usage{
		InputTokens:  int(input),
		OutputTokens: int(output),
		TotalTokens:  int(input + output),
	}
}

// stopReason translates why generation ended.
func stopReason(reason anthropicsdk.StopReason) llm.StopReason {
	switch reason {
	case anthropicsdk.StopReasonMaxTokens, "model_context_window_exceeded":
		// Both leave the response truncated, which is what a caller acts on.
		return llm.StopReasonMaxTokens
	case anthropicsdk.StopReasonStopSequence:
		return llm.StopReasonStopSequence
	case anthropicsdk.StopReasonToolUse:
		return llm.StopReasonToolUse
	case anthropicsdk.StopReasonRefusal:
		return llm.StopReasonContentFilter
	default:
		return llm.StopReasonEndTurn
	}
}
