package fetchpipeline

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

type responseCreator func(context.Context, responses.ResponseNewParams) (string, map[string]any, error)

// OpenAIModel adapts the OpenAI Responses API to ADK Go's model.LLM contract.
type OpenAIModel struct {
	name   string
	create responseCreator
}

func NewOpenAIModel(apiKey, name string) (*OpenAIModel, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("openai api key is empty")
	}
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("openai model is empty")
	}
	client := openai.NewClient(option.WithAPIKey(apiKey))
	return &OpenAIModel{
		name: name,
		create: func(ctx context.Context, params responses.ResponseNewParams) (string, map[string]any, error) {
			resp, err := client.Responses.New(ctx, params)
			if err != nil {
				return "", nil, err
			}
			return resp.OutputText(), map[string]any{"response_id": resp.ID}, nil
		},
	}, nil
}

func (m *OpenAIModel) Name() string { return m.name }

func (m *OpenAIModel) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		input := contentsText(req.Contents)
		if strings.TrimSpace(input) == "" {
			yield(nil, errors.New("openai model: empty input"))
			return
		}

		params := responses.ResponseNewParams{
			Model: shared.ResponsesModel(m.name),
			Input: responses.ResponseNewParamsInputUnion{OfString: openai.String(input)},
			Store: openai.Bool(false),
		}
		if req.Config != nil {
			if instruction := contentText(req.Config.SystemInstruction); instruction != "" {
				params.Instructions = openai.String(instruction)
			}
			if req.Config.MaxOutputTokens > 0 {
				params.MaxOutputTokens = openai.Int(int64(req.Config.MaxOutputTokens))
			}
			if req.Config.ResponseSchema != nil {
				format := responses.ResponseFormatTextConfigParamOfJSONSchema(
					"project_signal", openAIJSONSchema(req.Config.ResponseSchema),
				)
				format.OfJSONSchema.Strict = openai.Bool(true)
				params.Text = responses.ResponseTextConfigParam{Format: format}
			}
		}

		text, metadata, err := m.create(ctx, params)
		if err != nil {
			yield(nil, fmt.Errorf("openai responses: %w", err))
			return
		}
		if strings.TrimSpace(text) == "" {
			yield(nil, errors.New("openai responses: response contained no output text"))
			return
		}
		yield(&model.LLMResponse{
			Content:        genai.NewContentFromText(text, genai.RoleModel),
			CustomMetadata: metadata,
			ModelVersion:   m.name,
			FinishReason:   genai.FinishReasonStop,
		}, nil)
	}
}

func contentsText(contents []*genai.Content) string {
	var b strings.Builder
	for _, c := range contents {
		if c == nil {
			continue
		}
		text := contentText(c)
		if text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		if c.Role != "" {
			b.WriteString(c.Role)
			b.WriteString(":\n")
		}
		b.WriteString(text)
	}
	return b.String()
}

func contentText(content *genai.Content) string {
	if content == nil {
		return ""
	}
	var parts []string
	for _, part := range content.Parts {
		if part != nil && part.Text != "" && !part.Thought {
			parts = append(parts, part.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func openAIJSONSchema(s *genai.Schema) map[string]any {
	if s == nil {
		return nil
	}
	base := map[string]any{}
	switch s.Type {
	case genai.TypeObject:
		base["type"] = "object"
		properties := make(map[string]any, len(s.Properties))
		for name, property := range s.Properties {
			properties[name] = openAIJSONSchema(property)
		}
		base["properties"] = properties
		base["required"] = s.Required
		base["additionalProperties"] = false
	case genai.TypeArray:
		base["type"] = "array"
		base["items"] = openAIJSONSchema(s.Items)
	case genai.TypeString:
		base["type"] = "string"
	case genai.TypeInteger:
		base["type"] = "integer"
	case genai.TypeNumber:
		base["type"] = "number"
	case genai.TypeBoolean:
		base["type"] = "boolean"
	case genai.TypeNULL:
		base["type"] = "null"
	}
	if s.Description != "" {
		base["description"] = s.Description
	}
	if len(s.Enum) > 0 {
		base["enum"] = s.Enum
	}
	if s.Nullable != nil && *s.Nullable {
		delete(base, "description")
		return map[string]any{
			"anyOf": []any{base, map[string]any{"type": "null"}},
		}
	}
	return base
}

var _ model.LLM = (*OpenAIModel)(nil)
