package llm

import (
	"app/pkg/archive"
	"app/pkg/tools"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

type Config struct {
	URL         string `yaml:"url"`
	AccessToken string `yaml:"access_token"`

	Model     string `yaml:"model"`
	MaxTokens int    `yaml:"max_tokens"`
	MinTokens int    `yaml:"min_tokens"`

	Timeout time.Duration `yaml:"timeout"`
}

type Client struct {
	httpClient HTTPClient
	cfg        *Config
}

func New(httpClient HTTPClient, cfg *Config) *Client {
	return &Client{
		httpClient: httpClient,
		cfg:        cfg,
	}
}

type ImageURL struct {
	URL string `json:"url"`

	// ref stands in for a data URI in the archived request body
	ref string
}

type MessageContent struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

type ToolFunctionDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type Tool struct {
	Type     string          `json:"type"`
	Function ToolFunctionDef `json:"function"`
}

type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

type Message struct {
	Role       string
	Content    []MessageContent
	StrContent string     // plain string content for tool result messages
	ToolCalls  []ToolCall // set on assistant messages requesting tool calls
	ToolCallID string     // set on tool result messages
}

func (m Message) MarshalJSON() ([]byte, error) {
	raw := struct {
		Role       string      `json:"role"`
		Content    interface{} `json:"content"`
		ToolCalls  []ToolCall  `json:"tool_calls,omitempty"`
		ToolCallID string      `json:"tool_call_id,omitempty"`
	}{
		Role:       m.Role,
		ToolCalls:  m.ToolCalls,
		ToolCallID: m.ToolCallID,
	}
	if m.StrContent != "" {
		raw.Content = m.StrContent
	} else if m.Content != nil {
		raw.Content = m.Content
	} else if len(m.ToolCalls) > 0 {
		// Qwen jinja templates expect a string content alongside tool_calls rather than null.
		raw.Content = ""
	}
	return json.Marshal(raw)
}

type StructuredOutputs struct {
	JSON json.RawMessage `json:"json,omitempty"`
}

type JSONSchemaFormat struct {
	Name   string          `json:"name"`
	Strict bool            `json:"strict,omitempty"`
	Schema json.RawMessage `json:"schema"`
}

type ResponseFormat struct {
	Type       string            `json:"type"`
	JSONSchema *JSONSchemaFormat `json:"json_schema,omitempty"`
}

type ChatRequest struct {
	Model             string             `json:"model"`
	Messages          []Message          `json:"messages"`
	MaxTokens         int                `json:"max_tokens"`
	Stop              []string           `json:"stop,omitempty"`
	StructuredOutputs *StructuredOutputs `json:"structured_outputs,omitempty"`
	ResponseFormat    *ResponseFormat    `json:"response_format,omitempty"`
	Temperature       *float64           `json:"temperature,omitempty"`
	TopK              *int               `json:"top_k,omitempty"`
	TopP              *float64           `json:"top_p,omitempty"`
	MinP              *float64           `json:"min_p,omitempty"`
	RepeatPenalty     *float64           `json:"repeat_penalty,omitempty"`
	RepeatLastN       *int               `json:"repeat_last_n,omitempty"`
	PresencePenalty   *float64           `json:"presence_penalty,omitempty"`
	FrequencyPenalty  *float64           `json:"frequency_penalty,omitempty"`
	DryMultiplier     *float64           `json:"dry_multiplier,omitempty"`
	DryBase           *float64           `json:"dry_base,omitempty"`
	DryAllowedLength  *int               `json:"dry_allowed_length,omitempty"`
	DryPenaltyLastN   *int               `json:"dry_penalty_last_n,omitempty"`
	Tools             []Tool             `json:"tools,omitempty"`
	// ChatTemplateKwargs passes extra vars into the model's jinja chat template.
	ChatTemplateKwargs map[string]any `json:"chat_template_kwargs,omitempty"`
}

type ChatResponseMessage struct {
	Content   string     `json:"content"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
}

type ChatResponseChoice struct {
	Message      ChatResponseMessage `json:"message"`
	FinishReason string              `json:"finish_reason"`
}

type ChatUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

type ChatResponse struct {
	Model   string               `json:"model"`
	Choices []ChatResponseChoice `json:"choices"`
	Usage   ChatUsage            `json:"usage"`
}

// Attachment is an image sent with a chat request. ID names it in the archived
// request in place of the bytes (a user image id).
type Attachment struct {
	ID          string
	Data        []byte
	ContentType string
}

type aiReq struct {
	Model            string   `json:"model"`
	Prompt           string   `json:"prompt"`
	MaxTokens        int      `json:"max_tokens"`
	Temperature      float64  `json:"temperature"`
	FrequencyPenalty float64  `json:"frequency_penalty"`
	Stop             []string `json:"stop"`
}

type aiChoice struct {
	Text    string `json:"text"`
	Message struct {
		Content string `json:"content"`
	} `json:"message"`
}

type aiResp struct {
	Choices []aiChoice `json:"choices"`
}

func (c *Client) reqAi(ctx context.Context, req *aiReq) ([]string, error) {
	data, err := json.Marshal(&req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal ai request struct: %w", err)
	}

	url := strings.TrimRight(c.cfg.URL, "/") + "/v1/completions"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("failed to create ai http request: %w", err)
	}

	request.Header.Set("Content-Type", "application/json")
	if c.cfg.AccessToken != "" {
		request.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.cfg.AccessToken))
	}

	start := time.Now()

	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("failed to do ai http request: %w", err)
	}
	defer tools.DrainAndClose(response.Body)

	responseData, err := io.ReadAll(response.Body)
	if err != nil {
		metrics.LLMErrors.WithLabelValues("500").Inc()
		return nil, fmt.Errorf("failed to read ai http response body: %w", err)
	}

	if response.StatusCode != http.StatusOK {
		metrics.LLMErrors.WithLabelValues(strconv.Itoa(response.StatusCode)).Inc()
		return nil, fmt.Errorf("unexpected status code: %d, body: %s", response.StatusCode, string(responseData))
	}

	var resp *aiResp
	if err := json.Unmarshal(responseData, &resp); err != nil {
		metrics.LLMErrors.WithLabelValues("500").Inc()
		return nil, fmt.Errorf("failed to unmarshal ai http response body: %w", err)
	}

	metrics.LLMQueryTime.Observe(time.Since(start).Seconds())

	out := make([]string, 0, len(resp.Choices))
	for _, ch := range resp.Choices {
		if ch.Text != "" {
			out = append(out, StripThinking(ch.Text))
			continue
		}
		if ch.Message.Content != "" {
			out = append(out, StripThinking(ch.Message.Content))
			continue
		}
		out = append(out, "")
	}
	return out, nil
}

func imageParts(images []Attachment) []MessageContent {
	parts := make([]MessageContent, 0, len(images))
	for _, att := range images {
		if len(att.Data) == 0 {
			continue
		}
		ctype := att.ContentType
		if ctype == "" {
			ctype = "image/png"
		}
		encoded := base64.StdEncoding.EncodeToString(att.Data)
		imageURL := fmt.Sprintf("data:%s;base64,%s", ctype, encoded)
		parts = append(parts, MessageContent{Type: "image_url", ImageURL: &ImageURL{URL: imageURL, ref: att.ID}})
	}
	return parts
}

func (c *Client) AskMessages(ctx context.Context, messages []Message, images []Attachment) (string, error) {
	if parts := imageParts(images); len(parts) > 0 {
		idx := -1
		for i := len(messages) - 1; i >= 0; i-- {
			if messages[i].Role == "user" {
				idx = i
				break
			}
		}

		if idx < 0 {
			messages = append(messages, Message{Role: "user", Content: []MessageContent{}})
			idx = len(messages) - 1
		}

		messages[idx].Content = append(messages[idx].Content, parts...)
	}

	req := &ChatRequest{
		Model:     c.cfg.Model,
		Messages:  messages,
		MaxTokens: c.cfg.MaxTokens,
		Stop:      []string{"###", "<START>", "<END>"},
	}

	resp, err := c.ReqChat(ctx, req)
	if err != nil {
		return "", fmt.Errorf("failed to do chat request: %w", err)
	}

	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("no choices returned from AI")
	}

	return StripThinking(resp.Choices[0].Message.Content), nil
}

func (c *Client) Ask(ctx context.Context, prompt string) (string, error) {
	variants, err := c.reqAi(ctx, &aiReq{
		Model:            c.cfg.Model,
		Prompt:           prompt,
		MaxTokens:        c.cfg.MaxTokens,
		Temperature:      0.5,
		FrequencyPenalty: 1.1,
		Stop:             []string{"###", "<START>", "<END>"},
	})
	if err != nil {
		return "", fmt.Errorf("failed to do ai request: %w", err)
	}

	longest := ""
	for _, v := range variants {
		if len(v) > len(longest) {
			longest = v
		}
	}
	return longest, nil
}

func (c *Client) AskChat(ctx context.Context, prompt string) (string, error) {
	temp := 0.5
	req := &ChatRequest{
		Model: c.cfg.Model,
		Messages: []Message{
			{Role: "user", Content: []MessageContent{{Type: "text", Text: prompt}}},
		},
		MaxTokens:   c.cfg.MaxTokens,
		Stop:        []string{"###", "<START>", "<END>"},
		Temperature: &temp,
	}

	resp, err := c.ReqChat(ctx, req)
	if err != nil {
		return "", fmt.Errorf("failed to do chat request: %w", err)
	}

	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("no choices returned from AI")
	}

	return StripThinking(resp.Choices[0].Message.Content), nil
}

func (c *Client) AskGuided(ctx context.Context, messages []Message, schema json.RawMessage, temperature float64) (string, error) {
	req := &ChatRequest{
		Model:     c.cfg.Model,
		Messages:  messages,
		MaxTokens: c.cfg.MaxTokens,
		StructuredOutputs: &StructuredOutputs{
			JSON: schema,
		},
	}
	if temperature == 0 {
		req.ApplySampler(SamplerDeterministic())
	} else {
		req.Temperature = &temperature
	}

	resp, err := c.ReqChat(ctx, req)
	if err != nil {
		return "", fmt.Errorf("failed to do guided chat request: %w", err)
	}

	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("no choices returned from AI")
	}

	return StripThinking(resp.Choices[0].Message.Content), nil
}

func (c *Client) GetModel() string  { return c.cfg.Model }
func (c *Client) GetMaxTokens() int { return c.cfg.MaxTokens }

// StripThinking removes chain-of-thought reasoning tokens from models
// like Apriel that output thinking before a final response delimiter.
func StripThinking(content string) string {
	if idx := strings.Index(content, "[BEGIN FINAL RESPONSE]"); idx >= 0 {
		content = content[idx+len("[BEGIN FINAL RESPONSE]"):]
	}
	if idx := strings.Index(content, "<|end|>"); idx >= 0 {
		content = content[:idx]
	}
	return strings.TrimSpace(content)
}

func (c *Client) ReqChat(ctx context.Context, req *ChatRequest) (*ChatResponse, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal chat request struct: %w", err)
	}

	chatURL := strings.TrimRight(c.cfg.URL, "/") + "/v1/chat/completions"

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, chatURL, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("failed to create chat http request: %w", err)
	}

	request.Header.Set("Content-Type", "application/json")
	if c.cfg.AccessToken != "" {
		request.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.cfg.AccessToken))
	}

	start := time.Now()

	call := archive.LLMCall{Model: req.Model, Endpoint: "chat", Request: archiveBody(req), At: start.UnixMilli()}
	defer func() {
		call.LatencyMs = int(time.Since(start).Milliseconds())
		archive.RecordLLM(ctx, call)
	}()

	response, err := c.httpClient.Do(request)
	if err != nil {
		call.Error = err.Error()
		return nil, fmt.Errorf("failed to do chat http request: %w", err)
	}
	defer tools.DrainAndClose(response.Body)

	responseData, err := io.ReadAll(response.Body)
	if err != nil {
		metrics.LLMErrors.WithLabelValues("500").Inc()
		call.Error = err.Error()
		return nil, fmt.Errorf("failed to read chat http response body: %w", err)
	}

	if response.StatusCode != http.StatusOK {
		metrics.LLMErrors.WithLabelValues(strconv.Itoa(response.StatusCode)).Inc()
		call.Error = fmt.Sprintf("status %d: %s", response.StatusCode, responseData)
		return nil, fmt.Errorf("unexpected status code: %d, body: %s", response.StatusCode, string(responseData))
	}

	var resp ChatResponse

	if err := json.Unmarshal(responseData, &resp); err != nil {
		metrics.LLMErrors.WithLabelValues("500").Inc()
		call.Error = err.Error()
		return nil, fmt.Errorf("failed to unmarshal chat http response body: %w", err)
	}

	metrics.LLMQueryTime.Observe(time.Since(start).Seconds())

	if len(resp.Choices) > 0 {
		call.Response = resp.Choices[0].Message.Content
	}
	// llama-server ignores the requested model name and reports the one it
	// loaded; that is the name worth archiving
	if resp.Model != "" {
		call.Model = resp.Model
	}
	call.PromptTok = resp.Usage.PromptTokens
	call.OutputTok = resp.Usage.CompletionTokens

	return &resp, nil
}

// archiveBody is the request as sent, with inline images replaced by their
// ids: a data URI is megabytes and the image already lives in the images bucket.
func archiveBody(req *ChatRequest) json.RawMessage {
	msgs := make([]Message, len(req.Messages))
	copy(msgs, req.Messages)
	for i, m := range msgs {
		var parts []MessageContent
		for j, p := range m.Content {
			if p.ImageURL == nil || !strings.HasPrefix(p.ImageURL.URL, "data:") {
				continue
			}
			if parts == nil {
				parts = make([]MessageContent, len(m.Content))
				copy(parts, m.Content)
			}
			parts[j].ImageURL = &ImageURL{URL: "image:" + p.ImageURL.ref}
		}
		if parts != nil {
			msgs[i].Content = parts
		}
	}
	r := *req
	r.Messages = msgs
	body, err := json.Marshal(&r)
	if err != nil {
		return nil
	}
	return body
}
