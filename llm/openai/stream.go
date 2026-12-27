package openai

import (
	"context"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/llm"

	openaisdk "github.com/openai/openai-go"
	"github.com/openai/openai-go/packages/ssestream"
)

// errStalled ends a stream that went longer than the configured timeout without
// sending anything.
var errStalled = errors.Wrap(context.DeadlineExceeded, "openai stream stalled")

// stallGuard cancels a stream's request when one wait on it takes too long.
//
// It times the waits rather than the stream, so neither a long answer nor a
// consumer that is slow between events counts against the limit.
type stallGuard struct {
	ctx     context.Context //nolint:containedctx // Its cause is read after the fact.
	cancel  context.CancelCauseFunc
	timer   *time.Timer
	timeout time.Duration
}

// newStallGuard derives the context the guarded request has to use. A timeout
// of zero guards nothing.
func newStallGuard(ctx context.Context, timeout time.Duration) (context.Context, *stallGuard) {
	ctx, cancel := context.WithCancelCause(ctx)

	return ctx, &stallGuard{ctx: ctx, cancel: cancel, timeout: timeout}
}

// arm starts the clock on one wait.
func (g *stallGuard) arm() {
	if g.timeout > 0 {
		g.timer = time.AfterFunc(g.timeout, func() { g.cancel(errStalled) })
	}
}

// disarm stops the clock.
func (g *stallGuard) disarm() {
	if g.timer != nil {
		g.timer.Stop()
	}
}

// explain replaces the cancellation error a stall surfaces as with the stall.
func (g *stallGuard) explain(err error) error {
	if errors.Is(context.Cause(g.ctx), errStalled) {
		return errStalled
	}

	return err
}

// release cancels the request.
func (g *stallGuard) release() {
	g.disarm()
	g.cancel(nil)
}

var _ llm.Stream = (*stream)(nil)

// stream adapts the SDK's chunk stream to llm.Stream.
type stream struct {
	err      error
	upstream *ssestream.Stream[openaisdk.ChatCompletionChunk]
	guard    *stallGuard
	finish   func(error, *llm.Usage)
	usage    *llm.Usage
	current  llm.Event
	reason   string
	pending  []llm.Event
	calls    []*openCall
	refused  bool
	stopped  bool
}

// openCall is a tool call being received.
type openCall struct {
	id    string
	name  string
	input strings.Builder
	index int64
}

// newStream wraps an SDK stream. finish is invoked exactly once, when the
// stream is exhausted, fails, or is closed, with the error that ended it if
// there was one and whatever usage had been reported.
func newStream(
	upstream *ssestream.Stream[openaisdk.ChatCompletionChunk],
	guard *stallGuard,
	finish func(error, *llm.Usage),
) *stream {
	return &stream{upstream: upstream, guard: guard, finish: finish}
}

// Next advances to the next event.
func (s *stream) Next() bool {
	for {
		if len(s.pending) > 0 {
			s.current, s.pending = s.pending[0], s.pending[1:]

			return true
		}

		if s.stopped {
			return false
		}

		s.receive()
	}
}

// Current returns the event Next advanced to.
func (s *stream) Current() llm.Event {
	return s.current
}

// Err returns the error that stopped the stream.
func (s *stream) Err() error {
	return s.err
}

// Close releases the stream, dropping any event not yet yielded. It is
// idempotent.
func (s *stream) Close() error {
	s.pending = nil
	s.stop(nil)

	return nil
}

// stop ends the stream and releases the response, once.
func (s *stream) stop(err error) {
	if s.stopped {
		return
	}

	s.stopped = true
	s.err = err
	s.guard.release()
	s.finish(err, s.usage)

	// The request is cancelled, so an error closing its body would only report
	// that.
	_ = s.upstream.Close() //nolint:errcheck // See above.
}

// receive waits for one upstream chunk and folds it in, or ends the stream.
func (s *stream) receive() {
	s.guard.arm()
	more := s.upstream.Next()
	s.guard.disarm()

	if more {
		chunk := s.upstream.Current()
		s.handle(&chunk)

		return
	}

	if err := s.upstream.Err(); err != nil {
		s.stop(normalizeError(s.guard.explain(err)))

		return
	}

	if s.reason == "" {
		// The last chunk with a choice says why it ended, so running out before
		// one did means the connection was cut short.
		s.stop(errors.Wrap(io.ErrUnexpectedEOF, "openai stream ended before the message did"))

		return
	}

	for _, call := range s.calls {
		s.pending = append(s.pending, llm.Event{
			Type:    llm.EventToolUse,
			ToolUse: toolUse(call.id, call.name, call.input.String()),
		})
	}

	s.pending = append(s.pending, llm.Event{
		Type:       llm.EventDone,
		StopReason: stopReason(s.reason, len(s.calls) > 0, s.refused),
		Usage:      s.usage,
	})
	s.stop(nil)
}

// handle folds in one chunk.
func (s *stream) handle(chunk *openaisdk.ChatCompletionChunk) {
	if chunk.JSON.Usage.Valid() {
		s.usage = usage(&chunk.Usage)
	}

	// The chunk carrying the usage has no choices.
	if len(chunk.Choices) == 0 {
		return
	}

	choice := &chunk.Choices[0]

	for _, text := range []string{choice.Delta.Content, choice.Delta.Refusal} {
		if text != "" {
			s.pending = append(s.pending, llm.Event{Type: llm.EventTextDelta, Text: text})
		}
	}

	if choice.Delta.Refusal != "" {
		s.refused = true
	}

	for i := range choice.Delta.ToolCalls {
		s.accumulate(&choice.Delta.ToolCalls[i])
	}

	if choice.FinishReason != "" {
		s.reason = choice.FinishReason
	}
}

// accumulate folds in one tool call delta.
//
// OpenAI sends a call's ID and name once, then argument fragments carrying only
// its index. Nothing marks a call as finished, and fragments of several may
// interleave, so calls are held until the stream ends.
//
// Some OpenAI-compatible servers instead repeat the ID on every delta, a few of
// them with all the arguments so far rather than the next fragment, and some
// leave every index at zero. So an ID identifies a call where there is one, and
// a repeated ID whose arguments begin with everything already received is taken
// as the whole.
func (s *stream) accumulate(delta *openaisdk.ChatCompletionChunkChoiceDeltaToolCall) {
	args := delta.Function.Arguments

	call := s.find(delta)
	if call == nil {
		if delta.ID == "" && delta.Function.Name == "" {
			// A fragment of a call that was never opened answers to nothing.
			return
		}

		call = &openCall{id: delta.ID, index: delta.Index}
		s.calls = append(s.calls, call)
	} else if delta.ID != "" && strings.HasPrefix(args, call.input.String()) {
		call.input.Reset()
	}

	call.input.WriteString(args)

	if delta.Function.Name != "" {
		call.name = delta.Function.Name
	}
}

// find returns the call a delta continues, or nil if it opens one.
func (s *stream) find(delta *openaisdk.ChatCompletionChunkChoiceDeltaToolCall) *openCall {
	// Latest first, for the servers whose indexes are all zero.
	for _, call := range slices.Backward(s.calls) {
		if delta.ID == "" && call.index == delta.Index || delta.ID != "" && call.id == delta.ID {
			return call
		}
	}

	return nil
}
