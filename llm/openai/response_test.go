package openai

import (
	"net/http"
	"testing"

	"github.com/primandproper/primitives-go/v3/llm"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestResponse(T *testing.T) {
	T.Parallel()

	T.Run("a refusal is text that ends in a content filter", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyJSON(http.StatusOK,
			completionJSON("stop", `{"role":"assistant","content":null,"refusal":"I can't"}`)))
		provider, _ := server.provider(t)

		result, err := provider.Completion(t.Context(), helloRequest())
		must.NoError(t, err)
		test.EqOp(t, "I can't", result.Text())
		test.EqOp(t, llm.StopReasonContentFilter, result.StopReason)
	})

	T.Run("absent choices and usage stay absent", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyJSON(http.StatusOK, `{"id":"chatcmpl-test","choices":[]}`))
		provider, _ := server.provider(t)

		result, err := provider.Completion(t.Context(), helloRequest())
		must.NoError(t, err)
		test.Eq(t, &llm.CompletionResponse{ID: "chatcmpl-test"}, result)
	})
}

func TestStopReason(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			reason      string
			want        llm.StopReason
			calledTools bool
			refused     bool
		}{
			{reason: "stop", want: llm.StopReasonEndTurn},
			{reason: "length", want: llm.StopReasonMaxTokens},
			{reason: "tool_calls", want: llm.StopReasonToolUse},
			{reason: "content_filter", want: llm.StopReasonContentFilter},
			{reason: "wandered_off", want: llm.StopReasonEndTurn},
			{reason: "stop", calledTools: true, want: llm.StopReasonToolUse},
			{reason: "stop", refused: true, want: llm.StopReasonContentFilter},
			// Cut off mid-call, so the call's arguments may be incomplete.
			{reason: "length", calledTools: true, want: llm.StopReasonMaxTokens},
		} {
			test.EqOp(t, tc.want, stopReason(tc.reason, tc.calledTools, tc.refused), test.Sprintf("%+v", tc))
		}
	})
}
