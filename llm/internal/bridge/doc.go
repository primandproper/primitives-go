/*
Package bridge translates between the platform's llm types and any-llm-go's.

It serves the OpenAI provider. any-llm-go speaks OpenAI's wire shape — a flat
message with sidecar tool calls — and the platform's model is ordered content
blocks, so something has to sit between them. The Anthropic provider does not
come through here: any-llm-go drops parts of that API this module promises, so
llm/anthropic translates to Anthropic's own SDK directly.

Three jobs:

Params and Response translate a request and its answer. The lossy edges are
documented on the functions that lose something.

NormalizeError maps any-llm-go's sentinels and typed errors onto the platform's,
so that a caller never has to import any-llm-go to find out it was rate limited.

Stream adapts any-llm-go's chunk/error channel pair to llm.Stream, and is where
the accumulator lives. any-llm-go passes streamed tool call deltas through raw:
OpenAI sends arguments as JSON fragments, with the ID and name only on the first,
while some OpenAI-compatible servers re-send the cumulative call every time.
Stream accumulates either into one complete llm.EventToolUse. See
accumulateToolCall for how it tells the two apart.
*/
package bridge
