package openai

import (
	"encoding/base64"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/llm"

	openaisdk "github.com/openai/openai-go"
	"github.com/openai/openai-go/shared"
)

// toolResultErrorPrefix marks a failed tool result. OpenAI has no flag for one,
// so the fact that a tool failed reaches the model as text or not at all.
const toolResultErrorPrefix = "error: "

// completionParams translates a request into the SDK's parameters, using model
// in place of the request's own.
//
// Every error it returns matches llm.ErrInvalidRequest.
func completionParams(req *llm.CompletionRequest, model string) (*openaisdk.ChatCompletionNewParams, error) {
	if req == nil {
		return nil, invalidRequest("nil completion request")
	}

	if len(req.Messages) == 0 {
		return nil, invalidRequest("completion request has no messages")
	}

	params := &openaisdk.ChatCompletionNewParams{
		Model:    model,
		Messages: make([]openaisdk.ChatCompletionMessageParamUnion, 0, len(req.Messages)+1),
	}

	params.Stop.OfStringArray = req.StopSequences

	if req.MaxTokens != nil {
		params.MaxCompletionTokens = openaisdk.Int(int64(*req.MaxTokens))
	}

	if req.Temperature != nil {
		params.Temperature = openaisdk.Float(*req.Temperature)
	}

	if req.TopP != nil {
		params.TopP = openaisdk.Float(*req.TopP)
	}

	if req.Seed != nil {
		params.Seed = openaisdk.Int(int64(*req.Seed))
	}

	if req.ParallelToolCalls != nil {
		params.ParallelToolCalls = openaisdk.Bool(*req.ParallelToolCalls)
	}

	switch req.ReasoningEffort {
	case "", llm.ReasoningEffortNone, llm.ReasoningEffortAuto:
		// See the package documentation for why these name no effort.
	default:
		params.ReasoningEffort = shared.ReasoningEffort(req.ReasoningEffort)
	}

	if req.System != "" {
		params.Messages = append(params.Messages, openaisdk.SystemMessage(req.System))
	}

	for i := range req.Messages {
		converted, err := messages(&req.Messages[i])
		if err != nil {
			return nil, errors.Wrapf(err, "message %d", i)
		}

		params.Messages = append(params.Messages, converted...)
	}

	for i := range req.Tools {
		converted, err := tool(&req.Tools[i])
		if err != nil {
			return nil, errors.Wrapf(err, "tool %d", i)
		}

		params.Tools = append(params.Tools, converted)
	}

	if err := applyToolChoice(params, req.ToolChoice); err != nil {
		return nil, err
	}

	if err := applyResponseFormat(params, req.ResponseFormat); err != nil {
		return nil, err
	}

	return params, nil
}

// messages translates one conversation turn.
//
// One turn can become several messages: OpenAI's carry exactly one tool_call_id
// each, so a tool message answering three calls becomes three.
func messages(msg *llm.Message) ([]openaisdk.ChatCompletionMessageParamUnion, error) {
	switch msg.Role {
	case llm.RoleUser:
		return userMessage(msg)
	case llm.RoleAssistant:
		return assistantMessage(msg)
	case llm.RoleTool:
		return toolMessages(msg)
	default:
		return nil, invalidRequest("unknown message role %q", msg.Role)
	}
}

// userMessage renders a user turn. Text alone goes over as a plain string, which
// every OpenAI-compatible server takes; an image makes it a list of parts.
func userMessage(msg *llm.Message) ([]openaisdk.ChatCompletionMessageParamUnion, error) {
	var hasImage bool

	parts := make([]openaisdk.ChatCompletionContentPartUnionParam, 0, len(msg.Content))

	for i := range msg.Content {
		part := &msg.Content[i]

		switch part.Type {
		case llm.PartText:
			parts = append(parts, openaisdk.TextContentPart(part.Text))
		case llm.PartImage:
			imageAddress, err := imageURL(part.Image)
			if err != nil {
				return nil, err
			}

			hasImage = true
			parts = append(parts, openaisdk.ImageContentPart(
				openaisdk.ChatCompletionContentPartImageImageURLParam{URL: imageAddress},
			))
		default:
			return nil, invalidRequest("user message cannot carry a %q part", part.Type)
		}
	}

	if hasImage {
		return []openaisdk.ChatCompletionMessageParamUnion{openaisdk.UserMessage(parts)}, nil
	}

	return []openaisdk.ChatCompletionMessageParamUnion{openaisdk.UserMessage(msg.Text())}, nil
}

// assistantMessage renders an assistant turn being replayed to the model.
// OpenAI keeps text and tool calls in separate fields, so their relative order
// is lost.
func assistantMessage(msg *llm.Message) ([]openaisdk.ChatCompletionMessageParamUnion, error) {
	out := openaisdk.AssistantMessage(msg.Text())

	for i := range msg.Content {
		part := &msg.Content[i]

		switch part.Type {
		case llm.PartText:
			// Already in the content.
		case llm.PartThinking, llm.PartRedactedThinking:
			// Chat Completions has nowhere to put reasoning. A transcript started
			// with another provider can still be continued here.
		case llm.PartToolUse:
			if part.ToolUse == nil {
				return nil, invalidRequest("tool_use part has no tool use")
			}

			use := toolUse(part.ToolUse.ID, part.ToolUse.Name, string(part.ToolUse.Input))
			out.OfAssistant.ToolCalls = append(out.OfAssistant.ToolCalls, openaisdk.ChatCompletionMessageToolCallParam{
				ID: use.ID,
				Function: openaisdk.ChatCompletionMessageToolCallFunctionParam{
					Name:      use.Name,
					Arguments: string(use.Input),
				},
			})
		default:
			return nil, invalidRequest("assistant message cannot carry a %q part", part.Type)
		}
	}

	return []openaisdk.ChatCompletionMessageParamUnion{out}, nil
}

// toolMessages renders a tool turn as one message per result.
func toolMessages(msg *llm.Message) ([]openaisdk.ChatCompletionMessageParamUnion, error) {
	out := make([]openaisdk.ChatCompletionMessageParamUnion, 0, len(msg.Content))

	for i := range msg.Content {
		part := &msg.Content[i]

		if part.Type != llm.PartToolResult {
			return nil, invalidRequest("tool message cannot carry a %q part", part.Type)
		}

		if part.ToolResult == nil {
			return nil, invalidRequest("tool_result part has no tool result")
		}

		content := part.ToolResult.Content
		if part.ToolResult.IsError {
			content = toolResultErrorPrefix + content
		}

		out = append(out, openaisdk.ToolMessage(content, part.ToolResult.ToolUseID))
	}

	return out, nil
}

// imageURL resolves an image to the one URL OpenAI takes, encoding inline bytes
// as a data URI.
func imageURL(img *llm.Image) (string, error) {
	if img == nil {
		return "", invalidRequest("image part has no image")
	}

	if len(img.Data) > 0 {
		if img.MediaType == "" {
			return "", invalidRequest("inline image data requires a media type")
		}

		return "data:" + img.MediaType + ";base64," + base64.StdEncoding.EncodeToString(img.Data), nil
	}

	if img.URL == "" {
		return "", invalidRequest("image part has neither data nor a URL")
	}

	return img.URL, nil
}

// tool translates a tool declaration. The schema goes over as it was given.
func tool(t *llm.Tool) (openaisdk.ChatCompletionToolParam, error) {
	if t.Name == "" {
		return openaisdk.ChatCompletionToolParam{}, invalidRequest("tool has no name")
	}

	out := openaisdk.ChatCompletionToolParam{
		Function: shared.FunctionDefinitionParam{Name: t.Name, Parameters: t.Schema},
	}

	if t.Description != "" {
		out.Function.Description = openaisdk.String(t.Description)
	}

	return out, nil
}

// applyToolChoice translates the tool choice.
func applyToolChoice(params *openaisdk.ChatCompletionNewParams, choice *llm.ToolChoice) error {
	if choice == nil {
		return nil
	}

	switch choice.Mode {
	case llm.ToolChoiceAuto, llm.ToolChoiceRequired, llm.ToolChoiceNone:
		// The SDK names this field for one of the three strings it carries.
		params.ToolChoice.OfAuto = openaisdk.String(string(choice.Mode))
	case llm.ToolChoiceSpecific:
		if choice.Name == "" {
			return invalidRequest("specific tool choice names no tool")
		}

		params.ToolChoice.OfChatCompletionNamedToolChoice = &openaisdk.ChatCompletionNamedToolChoiceParam{
			Function: openaisdk.ChatCompletionNamedToolChoiceFunctionParam{Name: choice.Name},
		}
	default:
		return invalidRequest("unknown tool choice mode %q", choice.Mode)
	}

	return nil
}

// applyResponseFormat translates a structured output request.
func applyResponseFormat(params *openaisdk.ChatCompletionNewParams, format *llm.ResponseFormat) error {
	if format == nil {
		return nil
	}

	if format.Name == "" {
		return invalidRequest("response format has no name")
	}

	if len(format.Schema) == 0 {
		return invalidRequest("response format has no schema")
	}

	params.ResponseFormat.OfJSONSchema = &shared.ResponseFormatJSONSchemaParam{
		JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
			Name:   format.Name,
			Schema: format.Schema,
			Strict: openaisdk.Bool(format.Strict),
		},
	}

	return nil
}
