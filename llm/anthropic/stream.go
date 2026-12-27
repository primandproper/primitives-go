package anthropic

import (
	"io"
	"strings"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/llm"

	anthropicsdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/packages/ssestream"
)

var _ llm.Stream = (*stream)(nil)

// stream adapts the SDK's event stream to llm.Stream.
//
// Anthropic brackets every content block in start and stop events and sends one
// block at a time, so only the open block needs holding.
type stream struct {
	err         error
	upstream    *ssestream.Stream[anthropicsdk.MessageStreamEventUnion]
	finish      func(error, *llm.Usage)
	usage       *llm.Usage
	current     llm.Event
	reason      llm.StopReason
	block       openBlock
	inputTokens int64
	stopped     bool
}

// openBlock is the content block being received.
type openBlock struct {
	kind      string
	id        string
	name      string
	signature string
	input     strings.Builder
}

// newStream wraps an SDK stream. finish is invoked exactly once, when the
// stream is exhausted, fails, or is closed, with the error that ended it if
// there was one and whatever usage had been reported.
func newStream(
	upstream *ssestream.Stream[anthropicsdk.MessageStreamEventUnion],
	finish func(error, *llm.Usage),
) *stream {
	return &stream{upstream: upstream, finish: finish}
}

// Next advances to the next event.
func (s *stream) Next() bool {
	for !s.stopped {
		if !s.upstream.Next() {
			err := s.upstream.Err()
			if err == nil {
				// message_stop ends the loop below, so running out of events
				// means the connection was cut short of it.
				err = errors.Wrap(io.ErrUnexpectedEOF, "anthropic stream ended before the message did")
			}

			s.stop(normalizeError(err))

			return false
		}

		event := s.upstream.Current()
		if s.handle(&event) {
			return true
		}
	}

	return false
}

// Current returns the event Next advanced to.
func (s *stream) Current() llm.Event {
	return s.current
}

// Err returns the error that stopped the stream.
func (s *stream) Err() error {
	return s.err
}

// Close releases the stream. It is idempotent.
func (s *stream) Close() error {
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
	s.finish(err, s.usage)

	// finish cancelled the request, so an error closing its body would only
	// report that.
	_ = s.upstream.Close() //nolint:errcheck // See above.
}

// handle folds in one upstream event, reporting whether it set current.
func (s *stream) handle(event *anthropicsdk.MessageStreamEventUnion) bool {
	switch event.Type {
	case "message_start":
		s.inputTokens = event.Message.Usage.InputTokens
	case "content_block_start":
		return s.startBlock(&event.ContentBlock)
	case "content_block_delta":
		return s.blockDelta(&event.Delta)
	case "content_block_stop":
		return s.stopBlock()
	case "message_delta":
		s.reason = stopReason(event.Delta.StopReason)
		s.usage = usage(s.inputTokens, event.Usage.OutputTokens)
	case "message_stop":
		s.stop(nil)

		return s.emit(llm.Event{Type: llm.EventDone, StopReason: s.reason, Usage: s.usage})
	}

	return false
}

//nolint:gocritic // Returned by value from Current, so there is no copy to save.
func (s *stream) emit(event llm.Event) bool {
	s.current = event

	return true
}

func (s *stream) startBlock(block *anthropicsdk.ContentBlockStartEventContentBlockUnion) bool {
	s.block = openBlock{kind: block.Type, id: block.ID, name: block.Name, signature: block.Signature}

	switch {
	case block.Type == blockRedactedThinking:
		return s.emit(llm.Event{Type: llm.EventRedactedThinking, Signature: block.Data})
	case block.Type == blockText && block.Text != "":
		return s.emit(llm.Event{Type: llm.EventTextDelta, Text: block.Text})
	case block.Type == blockThinking && block.Thinking != "":
		return s.emit(llm.Event{Type: llm.EventThinkingDelta, Text: block.Thinking})
	}

	return false
}

func (s *stream) blockDelta(delta *anthropicsdk.MessageStreamEventUnionDelta) bool {
	switch delta.Type {
	case "text_delta":
		return delta.Text != "" && s.emit(llm.Event{Type: llm.EventTextDelta, Text: delta.Text})
	case "thinking_delta":
		return delta.Thinking != "" && s.emit(llm.Event{Type: llm.EventThinkingDelta, Text: delta.Thinking})
	case "signature_delta":
		s.block.signature += delta.Signature
	case "input_json_delta":
		s.block.input.WriteString(delta.PartialJSON)
	}

	return false
}

func (s *stream) stopBlock() bool {
	switch s.block.kind {
	case blockThinking:
		return s.block.signature != "" &&
			s.emit(llm.Event{Type: llm.EventThinkingDelta, Signature: s.block.signature})
	case blockToolUse:
		return s.emit(llm.Event{
			Type:    llm.EventToolUse,
			ToolUse: toolUse(s.block.id, s.block.name, s.block.input.String()),
		})
	}

	return false
}
