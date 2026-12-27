package openai

import (
	"encoding/json"
	"testing"

	"github.com/primandproper/primitives-go/v3/llm"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestStream_toolCalls(T *testing.T) {
	T.Parallel()

	both := []llm.ToolUse{
		{ID: "call_1", Name: "lookup", Input: json.RawMessage(`{"q":"x"}`)},
		{ID: "call_2", Name: "now", Input: json.RawMessage(`{"tz":1}`)},
	}
	whole := both[:1]

	for title, tc := range map[string]struct {
		finish string
		deltas []string
		want   []llm.ToolUse
	}{
		"fragments, with the ID and name once": {
			deltas: []string{
				`[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":""}}]`,
				`[{"index":0,"function":{"arguments":"{\"q\""}}]`,
				`[{"index":0,"function":{"arguments":":\"x\"}"}}]`,
			},
			want: whole,
		},
		"a fragment that repeats what came before it": {
			deltas: []string{
				`[{"index":0,"id":"call_1","function":{"name":"lookup","arguments":"{\"a\":"}}]`,
				`[{"index":0,"function":{"arguments":"{\"a\":1}}"}}]`,
			},
			want: []llm.ToolUse{{ID: "call_1", Name: "lookup", Input: json.RawMessage(`{"a":{"a":1}}`)}},
		},
		"interleaved": {
			deltas: []string{
				`[{"index":0,"id":"call_1","function":{"name":"lookup","arguments":""}},{"index":1,"id":"call_2","function":{"name":"now","arguments":""}}]`,
				`[{"index":0,"function":{"arguments":"{\"q\""}},{"index":1,"function":{"arguments":"{\"tz\""}}]`,
				`[{"index":1,"function":{"arguments":":1}"}}]`,
				`[{"index":0,"function":{"arguments":":\"x\"}"}}]`,
			},
			want: both,
		},
		"every index zero": {
			deltas: []string{
				`[{"index":0,"id":"call_1","function":{"name":"lookup","arguments":"{\"q\":\"x\"}"}}]`,
				`[{"index":0,"id":"call_2","function":{"name":"now","arguments":"{\"tz\""}}]`,
				`[{"index":0,"function":{"arguments":":1}"}}]`,
			},
			want: both,
		},
		"the ID repeated on fragments": {
			deltas: []string{
				`[{"index":0,"id":"call_1","function":{"name":"lookup","arguments":"{\"q\""}}]`,
				`[{"index":0,"id":"call_1","function":{"arguments":":\"x\"}"}}]`,
			},
			want: whole,
		},
		"the whole call every time": {
			deltas: []string{
				`[{"index":0,"id":"call_1","function":{"name":"lookup","arguments":"{\"q\""}}]`,
				`[{"index":0,"id":"call_1","function":{"name":"lookup","arguments":"{\"q\":\"x\"}"}}]`,
			},
			want: whole,
		},
		"no arguments": {
			deltas: []string{`[{"index":0,"id":"call_1","function":{"name":"now","arguments":""}}]`},
			want:   []llm.ToolUse{{ID: "call_1", Name: "now", Input: json.RawMessage(`{}`)}},
		},
		"a fragment of nothing": {
			deltas: []string{`[{"index":0,"function":{"arguments":"{}"}}]`},
		},
		"forced by the tool choice, which finishes with stop": {
			finish: "stop",
			deltas: []string{`[{"index":0,"id":"call_1","function":{"name":"lookup","arguments":"{\"q\":\"x\"}"}}]`},
			want:   whole,
		},
	} {
		T.Run(title, func(t *testing.T) {
			t.Parallel()

			finish := tc.finish
			if finish == "" {
				finish = "tool_calls"
			}

			chunks := []string{deltaChunk(`{"content":"on it"}`)}
			for _, delta := range tc.deltas {
				chunks = append(chunks, deltaChunk(`{"tool_calls":`+delta+`}`))
			}

			server := newStubServer(t, replyChunks(append(chunks, finishChunk(finish))...))
			provider, _ := server.provider(t)

			stream, err := provider.Stream(t.Context(), helloRequest())
			must.NoError(t, err)
			t.Cleanup(func() { must.NoError(t, stream.Close()) })

			want := []llm.Event{{Type: llm.EventTextDelta, Text: "on it"}}
			for i := range tc.want {
				want = append(want, llm.Event{Type: llm.EventToolUse, ToolUse: &tc.want[i]})
			}

			want = append(want, llm.Event{Type: llm.EventDone, StopReason: llm.StopReasonToolUse})

			test.Eq(t, want, collect(t, stream))
			must.NoError(t, stream.Err())
		})
	}
}

func TestStream_refusal(T *testing.T) {
	T.Parallel()

	T.Run("is text that ends in a content filter", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyChunks(deltaChunk(`{"refusal":"I can't"}`), finishChunk("stop")))
		provider, _ := server.provider(t)

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)
		t.Cleanup(func() { must.NoError(t, stream.Close()) })

		test.Eq(t, []llm.Event{
			{Type: llm.EventTextDelta, Text: "I can't"},
			{Type: llm.EventDone, StopReason: llm.StopReasonContentFilter},
		}, collect(t, stream))
	})
}

func TestStream_Close(T *testing.T) {
	T.Parallel()

	T.Run("drops events received but not yet yielded", func(t *testing.T) {
		t.Parallel()

		server := newStubServer(t, replyChunks(
			deltaChunk(`{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"now","arguments":""}}]}`),
			finishChunk("tool_calls"),
		))
		provider, _ := server.provider(t)

		stream, err := provider.Stream(t.Context(), helloRequest())
		must.NoError(t, err)

		must.True(t, stream.Next())
		test.EqOp(t, llm.EventToolUse, stream.Current().Type)

		must.NoError(t, stream.Close())
		test.False(t, stream.Next())
		test.NoError(t, stream.Err())
	})
}
