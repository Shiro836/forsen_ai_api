package oai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"app/pkg/llm"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAskGuided_UsesJSONSchemaAndDisablesThinking(t *testing.T) {
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &captured))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"next_speaker_name\":\"Forsen\"}"}}]}`))
	}))
	defer srv.Close()

	client := New(&llm.Config{
		URL:         srv.URL,
		AccessToken: "test",
		Model:       "qwen36-hauhau",
		MaxTokens:   256,
		Timeout:     5 * time.Second,
	})

	schema := json.RawMessage(`{"type":"object","properties":{"next_speaker_name":{"type":"string","enum":["Forsen","END"]}},"required":["next_speaker_name"],"additionalProperties":false}`)
	msgs := []llm.Message{
		{Role: "system", Content: []llm.MessageContent{{Type: "text", Text: "director"}}},
		{Role: "user", Content: []llm.MessageContent{{Type: "text", Text: "pick next"}}},
	}

	got, err := client.AskGuided(context.Background(), msgs, schema, 0.0)
	require.NoError(t, err)
	assert.Equal(t, `{"next_speaker_name":"Forsen"}`, got)

	// Must keep the original 2 messages (no trailing second system message).
	sentMsgs, ok := captured["messages"].([]any)
	require.True(t, ok)
	assert.Len(t, sentMsgs, 2)

	rf, ok := captured["response_format"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "json_schema", rf["type"])
	js, ok := rf["json_schema"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, js["strict"])

	thinking, ok := captured["thinking"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "disabled", thinking["type"])

	kwargs, ok := captured["chat_template_kwargs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, false, kwargs["enable_thinking"])

	assert.Equal(t, float64(0), captured["temperature"])
	assert.Equal(t, float64(0), captured["presence_penalty"])
	assert.Equal(t, float64(0), captured["frequency_penalty"])
	assert.Equal(t, float64(1), captured["repeat_penalty"])
	assert.Equal(t, float64(0), captured["dry_multiplier"])
}

func TestAsk_DisablesThinkingAndZeroesPenaltiesOnLocalServer(t *testing.T) {
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &captured))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	client := New(&llm.Config{
		URL:         srv.URL,
		AccessToken: "test",
		Model:       "prod-hauhau36",
		MaxTokens:   256,
		Timeout:     5 * time.Second,
	})

	msgs := []llm.Message{
		{Role: "system", StrContent: "annotator"},
		{Role: "user", StrContent: "hello"},
	}

	got, err := client.Ask(context.Background(), msgs, 0.0)
	require.NoError(t, err)
	assert.Equal(t, "ok", got)

	thinking, ok := captured["thinking"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "disabled", thinking["type"])

	kwargs, ok := captured["chat_template_kwargs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, false, kwargs["enable_thinking"])

	assert.Equal(t, float64(0), captured["temperature"])
	assert.Equal(t, float64(0), captured["presence_penalty"])
	assert.Equal(t, float64(0), captured["frequency_penalty"])
	assert.Equal(t, float64(1), captured["repeat_penalty"])
	assert.Equal(t, float64(0), captured["dry_multiplier"])
}

func TestAsk_RemoteCompatibleOmitsLlamaOnlyPenalties(t *testing.T) {
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &captured))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	client := New(&llm.Config{
		URL:         srv.URL,
		AccessToken: "test",
		Model:       "deepseek-v4-flash",
		MaxTokens:   256,
		Timeout:     5 * time.Second,
	})
	client.dialect = dialectCompatible

	_, err := client.Ask(context.Background(), []llm.Message{{Role: "user", StrContent: "hello"}}, 0.0)
	require.NoError(t, err)

	kwargs, ok := captured["chat_template_kwargs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, false, kwargs["enable_thinking"])
	assert.Equal(t, float64(0), captured["presence_penalty"])
	assert.Equal(t, float64(0), captured["frequency_penalty"])
	_, hasRepeat := captured["repeat_penalty"]
	_, hasDry := captured["dry_multiplier"]
	assert.False(t, hasRepeat, "remote compatible endpoints must not receive llama.cpp repeat_penalty")
	assert.False(t, hasDry, "remote compatible endpoints must not receive llama.cpp dry_multiplier")
}

func TestDialectFor(t *testing.T) {
	assert.Equal(t, dialectOpenAI, dialectFor(""))
	assert.Equal(t, dialectOpenAI, dialectFor("https://api.openai.com/v1"))
	assert.Equal(t, dialectCompatible, dialectFor("https://api.deepseek.com"))
	assert.Equal(t, dialectCompatible, dialectFor("https://api.deepinfra.com/v1/openai"))
	assert.Equal(t, dialectLlama, dialectFor("http://localhost:3402/v1"))
	assert.Equal(t, dialectLlama, dialectFor("http://127.0.0.1:3334/v1"))
	assert.Equal(t, dialectLlama, dialectFor("http://[::1]:3402/v1"))
	assert.Equal(t, dialectLlama, dialectFor("http://192.168.1.10:3402/v1"))
}

func TestAskGuided_PreservesImageURLParts(t *testing.T) {
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &captured))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"ok\":true}"}}]}`))
	}))
	defer srv.Close()

	client := New(&llm.Config{
		URL:         srv.URL,
		AccessToken: "test",
		Model:       "vision-model",
		MaxTokens:   128,
		Timeout:     5 * time.Second,
	})

	msgs := []llm.Message{
		{Role: "system", StrContent: "router"},
		{Role: "user", Content: []llm.MessageContent{
			{Type: "text", Text: "describe"},
			{Type: "image_url", ImageURL: &llm.ImageURL{URL: "data:image/png;base64,AAAA"}},
		}},
	}
	got, err := client.AskGuided(context.Background(), msgs, nil, 0.0)
	require.NoError(t, err)
	assert.Equal(t, `{"ok":true}`, got)

	sentMsgs := captured["messages"].([]any)
	userMsg := sentMsgs[1].(map[string]any)
	parts, ok := userMsg["content"].([]any)
	require.True(t, ok, "multimodal user message must send content array")
	require.Len(t, parts, 2)
	imgPart := parts[1].(map[string]any)
	assert.Equal(t, "image_url", imgPart["type"])
	assert.Equal(t, "data:image/png;base64,AAAA", imgPart["image_url"].(map[string]any)["url"])

	// Archive copy redacts inline base64 data URIs.
	params := client.NewParams(client.convertMessages(msgs, 0), 0.0)
	redacted := string(archiveRequestBody(params))
	assert.NotContains(t, redacted, "AAAA")
	assert.Contains(t, redacted, "[image]")
}
