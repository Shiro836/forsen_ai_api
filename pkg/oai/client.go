package oai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"app/pkg/archive"
	"app/pkg/llm"

	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/shared"
)

// dialect is the request shape an endpoint accepts. GPT-5.x rejects any
// temperature but the default and rejects max_tokens; DeepSeek takes the
// classic parameters plus a thinking block.
type dialect int

const (
	dialectCompatible dialect = iota
	dialectOpenAI
	dialectLlama
)

// openai-go v1.12.0 predates the "none" tier that GPT-5.x accepts.
const reasoningNone shared.ReasoningEffort = "none"

type Client struct {
	API       openai.Client
	Model     string
	MaxTokens int64

	dialect dialect
}

// New builds a client for cfg. cfg.Timeout is a hard cap per request: the SDK
// does not retry past it. Zero leaves requests uncapped.
func New(cfg *llm.Config) *Client {
	opts := []option.RequestOption{option.WithAPIKey(cfg.AccessToken)}
	if cfg.URL != "" {
		opts = append(opts, option.WithBaseURL(cfg.URL))
	}
	if cfg.Timeout > 0 {
		opts = append(opts, option.WithRequestTimeout(cfg.Timeout))
	}
	return &Client{
		API:       openai.NewClient(opts...),
		Model:     cfg.Model,
		MaxTokens: int64(cfg.MaxTokens),
		dialect:   dialectFor(cfg.URL),
	}
}

func dialectFor(baseURL string) dialect {
	if baseURL == "" || strings.Contains(baseURL, "api.openai.com") {
		return dialectOpenAI
	}
	if isLocalEndpoint(baseURL) {
		return dialectLlama
	}
	return dialectCompatible
}

func isLocalEndpoint(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

// applyTuning sets sampling and length in the dialect's spelling. Reasoning is
// pinned off: measured on gpt-5.6-luna it tripled latency, spent ~10x the output
// tokens, and made spans less precise.
func (c *Client) applyTuning(params *openai.ChatCompletionNewParams, temperature float64) {
	if c.dialect == dialectOpenAI {
		if c.MaxTokens > 0 {
			params.MaxCompletionTokens = openai.Int(c.MaxTokens)
		}
		params.ReasoningEffort = reasoningNone
		return
	}

	params.Temperature = openai.Float(temperature)
	if temperature == 0 {
		params.PresencePenalty = openai.Float(0)
		params.FrequencyPenalty = openai.Float(0)
	}
	if c.MaxTokens > 0 {
		params.MaxTokens = openai.Int(c.MaxTokens)
	}
}

// compatOptions returns non-OpenAI JSON fields for compatible and local
// llama-server endpoints. llama-server-only penalty overrides stay off remote
// providers that may reject unknown keys.
func (c *Client) compatOptions(temperature float64, withThinking bool) []option.RequestOption {
	if c.dialect == dialectOpenAI {
		return nil
	}
	var opts []option.RequestOption
	if withThinking {
		opts = append(opts, option.WithJSONSet("thinking", map[string]string{"type": "disabled"}))
	}
	opts = append(opts, option.WithJSONSet("chat_template_kwargs", map[string]bool{"enable_thinking": false}))
	if c.dialect == dialectLlama && temperature == 0 {
		opts = append(opts,
			option.WithJSONSet("repeat_penalty", 1.0),
			option.WithJSONSet("dry_multiplier", 0.0),
		)
	}
	return opts
}

// NewParams builds chat params with model, length and sampling already in the
// dialect's spelling. Callers needing tools or a response format set them on
// the result rather than assembling ChatCompletionNewParams themselves.
func (c *Client) NewParams(messages []openai.ChatCompletionMessageParamUnion, temperature float64) openai.ChatCompletionNewParams {
	params := openai.ChatCompletionNewParams{
		Model:    shared.ChatModel(c.Model),
		Messages: messages,
	}
	c.applyTuning(&params, temperature)
	return params
}

func (c *Client) convertMessages(messages []llm.Message, extra int) []openai.ChatCompletionMessageParamUnion {
	out := make([]openai.ChatCompletionMessageParamUnion, 0, len(messages)+extra)
	for _, m := range messages {
		switch m.Role {
		case "system":
			out = append(out, openai.SystemMessage(flattenText(m)))
		case "assistant":
			out = append(out, openai.AssistantMessage(flattenText(m)))
		default:
			if parts := userContentParts(m); len(parts) > 0 {
				out = append(out, openai.UserMessage(parts))
			} else {
				out = append(out, openai.UserMessage(flattenText(m)))
			}
		}
	}
	return out
}

func userContentParts(m llm.Message) []openai.ChatCompletionContentPartUnionParam {
	hasImage := false
	for _, c := range m.Content {
		if c.Type == "image_url" && c.ImageURL != nil && c.ImageURL.URL != "" {
			hasImage = true
			break
		}
	}
	if !hasImage {
		return nil
	}
	parts := make([]openai.ChatCompletionContentPartUnionParam, 0, len(m.Content))
	if m.StrContent != "" {
		parts = append(parts, openai.TextContentPart(m.StrContent))
	}
	for _, c := range m.Content {
		switch c.Type {
		case "text":
			if c.Text != "" {
				parts = append(parts, openai.TextContentPart(c.Text))
			}
		case "image_url":
			if c.ImageURL != nil && c.ImageURL.URL != "" {
				parts = append(parts, openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{
					URL: c.ImageURL.URL,
				}))
			}
		}
	}
	return parts
}

func flattenText(m llm.Message) string {
	if m.StrContent != "" {
		return m.StrContent
	}
	var b strings.Builder
	for _, c := range m.Content {
		if c.Type == "text" && c.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

// AskGuided runs a chat completion constrained to schema via json_schema
// (falling back to json_object when schema is empty) with reasoning disabled.
func (c *Client) AskGuided(ctx context.Context, messages []llm.Message, schema json.RawMessage, temperature float64) (string, error) {
	params := openai.ChatCompletionNewParams{
		Model:    shared.ChatModel(c.Model),
		Messages: c.convertMessages(messages, 0),
	}
	if len(schema) > 0 {
		params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
			OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{
				JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
					Name:   "guided_response",
					Schema: schema,
					Strict: openai.Bool(true),
				},
			},
		}
	} else {
		params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
			OfJSONObject: &shared.ResponseFormatJSONObjectParam{},
		}
	}
	c.applyTuning(&params, temperature)

	return c.complete(ctx, params, c.compatOptions(temperature, true)...)
}

// Ask runs a plain (non-JSON) chat completion and returns the assistant's raw
// text. Use this when the model must return free-form or verbatim text (e.g.
// content annotated in place); AskGuided forces json_object mode, whose escaping
// would corrupt such output.
func (c *Client) Ask(ctx context.Context, messages []llm.Message, temperature float64) (string, error) {
	params := openai.ChatCompletionNewParams{
		Model:    shared.ChatModel(c.Model),
		Messages: c.convertMessages(messages, 0),
	}
	c.applyTuning(&params, temperature)

	return c.complete(ctx, params, c.compatOptions(temperature, true)...)
}

// complete runs the request and records it for the message archive. Options
// applied through reqOpts (the deepseek thinking switch) are not part of the
// recorded body.
func (c *Client) complete(ctx context.Context, params openai.ChatCompletionNewParams, reqOpts ...option.RequestOption) (string, error) {
	body := archiveRequestBody(params)
	start := time.Now()
	call := archive.LLMCall{Model: c.Model, Endpoint: "oai", Request: body, At: start.UnixMilli()}
	defer func() {
		call.LatencyMs = int(time.Since(start).Milliseconds())
		archive.RecordLLM(ctx, call)
	}()

	resp, err := c.API.Chat.Completions.New(ctx, params, reqOpts...)
	if err != nil {
		call.Error = err.Error()
		return "", fmt.Errorf("oai chat: %w", err)
	}
	if resp.Model != "" {
		call.Model = resp.Model
	}
	call.PromptTok = int(resp.Usage.PromptTokens)
	call.OutputTok = int(resp.Usage.CompletionTokens)
	if len(resp.Choices) == 0 {
		call.Error = "no choices returned"
		return "", fmt.Errorf("oai: no choices returned")
	}
	call.Response = resp.Choices[0].Message.Content
	return call.Response, nil
}

// archiveRequestBody marshals params for ClickHouse logging while redacting
// inline base64 image payloads so image bytes do not bloat archive rows.
func archiveRequestBody(params openai.ChatCompletionNewParams) []byte {
	raw, err := json.Marshal(params)
	if err != nil || !strings.Contains(string(raw), "data:image/") {
		return raw
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return raw
	}
	if msgs, ok := doc["messages"].([]any); ok {
		for _, m := range msgs {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			parts, ok := mm["content"].([]any)
			if !ok {
				continue
			}
			for _, p := range parts {
				pm, ok := p.(map[string]any)
				if !ok {
					continue
				}
				if iu, ok := pm["image_url"].(map[string]any); ok {
					if u, ok := iu["url"].(string); ok && strings.HasPrefix(u, "data:image/") {
						iu["url"] = "[image]"
					}
				}
			}
		}
	}
	redacted, err := json.Marshal(doc)
	if err != nil {
		return raw
	}
	return redacted
}
