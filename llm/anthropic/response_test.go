package anthropic

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/llm"

	anthropicsdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/shoenig/test"
)

func TestStopReason(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		for reason, want := range map[anthropicsdk.StopReason]llm.StopReason{
			"end_turn":                      llm.StopReasonEndTurn,
			"max_tokens":                    llm.StopReasonMaxTokens,
			"model_context_window_exceeded": llm.StopReasonMaxTokens,
			"stop_sequence":                 llm.StopReasonStopSequence,
			"tool_use":                      llm.StopReasonToolUse,
			"refusal":                       llm.StopReasonContentFilter,
			"something new":                 llm.StopReasonEndTurn,
		} {
			test.EqOp(t, want, stopReason(reason))
		}
	})
}
