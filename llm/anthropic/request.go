package anthropic

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"strings"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/llm"

	anthropicsdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
)

// defaultMaxTokens is sent when the request names no limit, since Anthropic
// requires one.
const defaultMaxTokens = 4096

// messageParams translates a request into the SDK's parameters, using model in
// place of the request's own.
//
// Every error it returns matches llm.ErrInvalidRequest.
func messageParams(req *llm.CompletionRequest, model string) (*anthropicsdk.MessageNewParams, error) {
	if req == nil {
		return nil, invalidRequest("nil completion request")
	}

	if len(req.Messages) == 0 {
		return nil, invalidRequest("completion request has no messages")
	}

	params := &anthropicsdk.MessageNewParams{
		Model:         model,
		MaxTokens:     defaultMaxTokens,
		StopSequences: req.StopSequences,
		Messages:      make([]anthropicsdk.MessageParam, 0, len(req.Messages)),
	}

	if req.MaxTokens != nil {
		params.MaxTokens = int64(*req.MaxTokens)
	}

	if req.System != "" {
		params.System = []anthropicsdk.TextBlockParam{{Text: req.System}}
	}

	if req.Temperature != nil {
		params.Temperature = anthropicsdk.Float(*req.Temperature)
	}

	if req.TopP != nil {
		params.TopP = anthropicsdk.Float(*req.TopP)
	}

	for i := range req.Messages {
		msg, err := message(&req.Messages[i])
		if err != nil {
			return nil, errors.Wrapf(err, "message %d", i)
		}

		params.Messages = append(params.Messages, msg)
	}

	for i := range req.Tools {
		converted, err := tool(&req.Tools[i])
		if err != nil {
			return nil, errors.Wrapf(err, "tool %d", i)
		}

		params.Tools = append(params.Tools, converted)
	}

	choice, err := toolChoice(req)
	if err != nil {
		return nil, err
	}

	params.ToolChoice = choice

	if req.ResponseFormat != nil {
		if len(req.ResponseFormat.Schema) == 0 {
			return nil, invalidRequest("response format has no schema")
		}

		params.OutputConfig.Format.Schema = req.ResponseFormat.Schema
	}

	if err = applyReasoning(params, req); err != nil {
		return nil, err
	}

	return params, nil
}

// message translates one conversation turn, preserving the order of its parts.
func message(msg *llm.Message) (anthropicsdk.MessageParam, error) {
	var convert func(*llm.Part) (*anthropicsdk.ContentBlockParamUnion, error)

	// Anthropic has no tool role: results travel in a user message, all of a
	// turn's together.
	role := anthropicsdk.MessageParamRoleUser

	switch msg.Role {
	case llm.RoleUser:
		convert = userBlock
	case llm.RoleAssistant:
		role = anthropicsdk.MessageParamRoleAssistant
		convert = assistantBlock
	case llm.RoleTool:
		convert = toolResultBlock
	default:
		return anthropicsdk.MessageParam{}, invalidRequest("unknown message role %q", msg.Role)
	}

	out := anthropicsdk.MessageParam{Role: role}

	for i := range msg.Content {
		block, err := convert(&msg.Content[i])
		if err != nil {
			return anthropicsdk.MessageParam{}, err
		}

		if block != nil {
			out.Content = append(out.Content, *block)
		}
	}

	if len(out.Content) == 0 {
		return anthropicsdk.MessageParam{}, invalidRequest("%s message has no content to send", msg.Role)
	}

	return out, nil
}

// textBlock renders text, or nothing for an empty run, which Anthropic rejects.
func textBlock(text string) *anthropicsdk.ContentBlockParamUnion {
	if text == "" {
		return nil
	}

	return new(anthropicsdk.NewTextBlock(text))
}

func userBlock(part *llm.Part) (*anthropicsdk.ContentBlockParamUnion, error) {
	switch part.Type {
	case llm.PartText:
		return textBlock(part.Text), nil
	case llm.PartImage:
		return imageBlock(part.Image)
	default:
		return nil, invalidRequest("user message cannot carry a %q part", part.Type)
	}
}

func assistantBlock(part *llm.Part) (*anthropicsdk.ContentBlockParamUnion, error) {
	switch part.Type {
	case llm.PartText:
		return textBlock(part.Text), nil
	case llm.PartThinking:
		// Unsigned reasoning came from another provider or was assembled by
		// hand. Anthropic would refuse the whole request over it.
		if part.Signature == "" {
			return nil, nil //nolint:nilnil // A part with nothing to send is not an error.
		}

		return new(anthropicsdk.NewThinkingBlock(part.Signature, part.Text)), nil
	case llm.PartRedactedThinking:
		if part.Signature == "" {
			return nil, invalidRequest("redacted_thinking part has no signature")
		}

		return new(anthropicsdk.NewRedactedThinkingBlock(part.Signature)), nil
	case llm.PartToolUse:
		if part.ToolUse == nil {
			return nil, invalidRequest("tool_use part has no tool use")
		}

		input := part.ToolUse.Input
		if len(input) == 0 {
			input = json.RawMessage(`{}`)
		}

		var object map[string]json.RawMessage
		if err := json.Unmarshal(input, &object); err != nil || object == nil {
			return nil, invalidRequest("input of tool use %q is not a JSON object", part.ToolUse.ID)
		}

		return new(anthropicsdk.NewToolUseBlock(part.ToolUse.ID, input, part.ToolUse.Name)), nil
	default:
		return nil, invalidRequest("assistant message cannot carry a %q part", part.Type)
	}
}

func toolResultBlock(part *llm.Part) (*anthropicsdk.ContentBlockParamUnion, error) {
	if part.Type != llm.PartToolResult {
		return nil, invalidRequest("tool message cannot carry a %q part", part.Type)
	}

	result := part.ToolResult
	if result == nil {
		return nil, invalidRequest("tool_result part has no tool result")
	}

	block := &anthropicsdk.ToolResultBlockParam{
		ToolUseID: result.ToolUseID,
		IsError:   anthropicsdk.Bool(result.IsError),
	}

	// A tool may legitimately produce nothing, but an empty text block is
	// rejected, so the content is left off instead.
	if result.Content != "" {
		block.Content = []anthropicsdk.ToolResultBlockParamContentUnion{
			{OfText: &anthropicsdk.TextBlockParam{Text: result.Content}},
		}
	}

	return &anthropicsdk.ContentBlockParamUnion{OfToolResult: block}, nil
}

// imageBlock renders an image. Anthropic takes inline bytes and URLs as
// different sources, so a data: URI is taken apart rather than passed as a URL.
func imageBlock(img *llm.Image) (*anthropicsdk.ContentBlockParamUnion, error) {
	if img == nil {
		return nil, invalidRequest("image part has no image")
	}

	if len(img.Data) > 0 {
		if img.MediaType == "" {
			return nil, invalidRequest("inline image data requires a media type")
		}

		return new(anthropicsdk.NewImageBlockBase64(img.MediaType, base64.StdEncoding.EncodeToString(img.Data))), nil
	}

	if img.URL == "" {
		return nil, invalidRequest("image part has neither data nor a URL")
	}

	rest, isData := strings.CutPrefix(img.URL, "data:")
	if !isData {
		return new(anthropicsdk.NewImageBlock(anthropicsdk.URLImageSourceParam{URL: img.URL})), nil
	}

	header, data, hasData := strings.Cut(rest, ",")
	mediaType, isBase64 := strings.CutSuffix(header, ";base64")
	mediaType, _, _ = strings.Cut(mediaType, ";")

	if !hasData || !isBase64 || mediaType == "" {
		return nil, invalidRequest("image data URI must be base64 with a media type")
	}

	return new(anthropicsdk.NewImageBlockBase64(mediaType, data)), nil
}

// tool translates a tool declaration.
//
// The schema overrides the SDK's typed one, which has fields for properties and
// required only, so that every keyword reaches the API. The one thing supplied
// is the top-level type, which Anthropic requires and which can only be object.
func tool(t *llm.Tool) (anthropicsdk.ToolUnionParam, error) {
	if t.Name == "" {
		return anthropicsdk.ToolUnionParam{}, invalidRequest("tool has no name")
	}

	out := &anthropicsdk.ToolParam{Name: t.Name}
	if t.Description != "" {
		out.Description = anthropicsdk.String(t.Description)
	}

	schema := t.Schema
	if _, ok := schema["type"]; !ok {
		schema = make(map[string]any, len(t.Schema)+1)
		maps.Copy(schema, t.Schema)
		schema["type"] = "object"
	}

	out.InputSchema = param.Override[anthropicsdk.ToolInputSchemaParam](schema)

	return anthropicsdk.ToolUnionParam{OfTool: out}, nil
}

// toolChoice translates the tool choice, along with ParallelToolCalls, which
// Anthropic makes a property of it.
func toolChoice(req *llm.CompletionRequest) (anthropicsdk.ToolChoiceUnionParam, error) {
	var (
		out             anthropicsdk.ToolChoiceUnionParam
		disableParallel param.Opt[bool]
	)

	if req.ParallelToolCalls != nil {
		disableParallel = anthropicsdk.Bool(!*req.ParallelToolCalls)
	}

	mode := llm.ToolChoiceAuto
	if req.ToolChoice != nil {
		mode = req.ToolChoice.Mode
	} else if len(req.Tools) == 0 || req.ParallelToolCalls == nil {
		return out, nil
	}

	switch mode {
	case llm.ToolChoiceAuto:
		out.OfAuto = &anthropicsdk.ToolChoiceAutoParam{DisableParallelToolUse: disableParallel}
	case llm.ToolChoiceRequired:
		out.OfAny = &anthropicsdk.ToolChoiceAnyParam{DisableParallelToolUse: disableParallel}
	case llm.ToolChoiceNone:
		out.OfNone = new(anthropicsdk.NewToolChoiceNoneParam())
	case llm.ToolChoiceSpecific:
		if req.ToolChoice.Name == "" {
			return out, invalidRequest("specific tool choice names no tool")
		}

		out.OfTool = &anthropicsdk.ToolChoiceToolParam{
			Name:                   req.ToolChoice.Name,
			DisableParallelToolUse: disableParallel,
		}
	default:
		return out, invalidRequest("unknown tool choice mode %q", mode)
	}

	return out, nil
}

// applyReasoning translates the reasoning effort. See the package documentation
// for how the two generations of model differ.
func applyReasoning(params *anthropicsdk.MessageNewParams, req *llm.CompletionRequest) error {
	var (
		effort anthropicsdk.OutputConfigEffort
		budget int64
	)

	switch req.ReasoningEffort {
	case "":
		return nil
	case llm.ReasoningEffortNone:
		params.Thinking.OfDisabled = new(anthropicsdk.NewThinkingConfigDisabledParam())

		return nil
	case llm.ReasoningEffortLow:
		effort, budget = anthropicsdk.OutputConfigEffortLow, 1024
	case llm.ReasoningEffortMedium:
		effort, budget = anthropicsdk.OutputConfigEffortMedium, 4096
	case llm.ReasoningEffortHigh:
		effort, budget = anthropicsdk.OutputConfigEffortHigh, 16384
	case llm.ReasoningEffortAuto:
		// No effort is named, which is how the model is left to its default.
		// The headroom is high's, that being the usual one.
		budget = 16384
	default:
		return invalidRequest("unknown reasoning effort %q", req.ReasoningEffort)
	}

	if takesThinkingBudget(params.Model) {
		// These models have no automatic setting, and think only when told to.
		if req.ReasoningEffort == llm.ReasoningEffortAuto {
			return nil
		}

		params.Thinking = anthropicsdk.ThinkingConfigParamOfEnabled(budget)
		// The API requires max_tokens to exceed the budget, so this one applies
		// to a limit the caller chose as well.
		params.MaxTokens = max(params.MaxTokens, 2*budget)

		return nil
	}

	params.Thinking.OfAdaptive = &anthropicsdk.ThinkingConfigAdaptiveParam{
		// Newer models default to withholding the text, and a caller that asked
		// for reasoning is promised PartThinking parts.
		Display: anthropicsdk.ThinkingConfigAdaptiveDisplaySummarized,
	}
	params.OutputConfig.Effort = effort

	if req.MaxTokens == nil {
		params.MaxTokens = max(params.MaxTokens, 2*budget)
	}

	return nil
}

// takesThinkingBudget reports whether a model predates adaptive thinking.
//
// The older generation is the one listed because it is finished: every model
// released since takes adaptive thinking, and most reject a budget.
func takesThinkingBudget(model string) bool {
	switch model {
	case "claude-opus-4", "claude-sonnet-4":
		return true
	}

	for _, prefix := range []string{
		"claude-3",
		"claude-opus-4-0", "claude-opus-4-1", "claude-opus-4-2025", "claude-opus-4-5",
		"claude-sonnet-4-0", "claude-sonnet-4-2025", "claude-sonnet-4-5",
		"claude-haiku-4-5",
	} {
		if strings.HasPrefix(model, prefix) {
			return true
		}
	}

	return false
}
