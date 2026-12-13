package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const defaultEmbedTimeout = 5 * time.Second

// EmbedClient calls an HTTP embedding endpoint supporting prompt_name (such as
// the local Qwen3-Embedding-0.6B server).
type EmbedClient struct {
	endpoint   string
	model      string
	httpClient *http.Client
}

// NewEmbedClient returns nil when baseURL is empty.
func NewEmbedClient(baseURL, model string, timeout time.Duration) *EmbedClient {
	trimmed := strings.TrimSpace(baseURL)
	if trimmed == "" {
		return nil
	}
	if timeout <= 0 {
		timeout = defaultEmbedTimeout
	}
	return &EmbedClient{
		endpoint:   normalizeEndpointURL(trimmed, "/embeddings"),
		model:      strings.TrimSpace(model),
		httpClient: &http.Client{Timeout: timeout},
	}
}

func normalizeEndpointURL(raw, defaultPath string) string {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		return strings.TrimRight(trimmed, "/")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = defaultPath
	}
	return u.String()
}

// Embed encodes a single text using promptName ("query" for retrieval queries,
// "" for stored documents).
func (c *EmbedClient) Embed(ctx context.Context, text, promptName string) ([]float32, error) {
	vecs, err := c.EmbedBatch(ctx, []string{text}, promptName)
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

// EmbedBatch encodes a batch of texts in a single HTTP request.
func (c *EmbedClient) EmbedBatch(ctx context.Context, texts []string, promptName string) ([][]float32, error) {
	if c == nil {
		return nil, fmt.Errorf("embed client is nil")
	}
	if len(texts) == 0 {
		return nil, nil
	}

	payload := struct {
		Input      []string `json:"input"`
		PromptName string   `json:"prompt_name"`
		Model      string   `json:"model,omitempty"`
	}{
		Input:      texts,
		PromptName: promptName,
		Model:      c.model,
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal embed request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return nil, fmt.Errorf("build embed request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embed POST %s: %w", c.endpoint, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read embed response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embed HTTP %d from %s: %s", resp.StatusCode, c.endpoint, truncateChars(string(body), 400))
	}

	vecs, err := parseEmbeddingsResponse(body, len(texts))
	if err != nil {
		return nil, fmt.Errorf("parse embed response from %s: %w", c.endpoint, err)
	}
	return vecs, nil
}

func parseEmbeddingsResponse(body []byte, expected int) ([][]float32, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty response body")
	}

	if trimmed[0] == '[' {
		var matrix [][]float32
		if err := json.Unmarshal(trimmed, &matrix); err == nil && len(matrix) == expected {
			valid := true
			for _, v := range matrix {
				if len(v) == 0 {
					valid = false
					break
				}
			}
			if valid {
				return matrix, nil
			}
		}
		var indexed []struct {
			Index     int             `json:"index"`
			Embedding json.RawMessage `json:"embedding"`
		}
		if err := json.Unmarshal(trimmed, &indexed); err == nil && len(indexed) == expected {
			sort.Slice(indexed, func(i, j int) bool { return indexed[i].Index < indexed[j].Index })
			out := make([][]float32, expected)
			for i, item := range indexed {
				vec, err := decodeFloatVector(item.Embedding)
				if err != nil {
					return nil, fmt.Errorf("decode indexed embedding %d: %w", i, err)
				}
				out[i] = vec
			}
			return out, nil
		}
		return nil, fmt.Errorf("unrecognized array format: %s", truncateChars(string(trimmed), 250))
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, fmt.Errorf("unmarshal json: %w", err)
	}

	if rawData, ok := obj["data"]; ok {
		var items []struct {
			Index     int             `json:"index"`
			Embedding json.RawMessage `json:"embedding"`
		}
		if err := json.Unmarshal(rawData, &items); err != nil {
			return nil, fmt.Errorf("decode data field: %w", err)
		}
		if len(items) != expected {
			return nil, fmt.Errorf("expected %d embeddings in data, got %d", expected, len(items))
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Index < items[j].Index })
		out := make([][]float32, expected)
		for i, item := range items {
			vec, err := decodeFloatVector(item.Embedding)
			if err != nil {
				return nil, fmt.Errorf("decode data[%d].embedding: %w", i, err)
			}
			out[i] = vec
		}
		return out, nil
	}

	if rawEmb, ok := obj["embeddings"]; ok {
		var matrix [][]float32
		if err := json.Unmarshal(rawEmb, &matrix); err != nil {
			return nil, fmt.Errorf("decode embeddings field: %w", err)
		}
		if len(matrix) != expected {
			return nil, fmt.Errorf("expected %d embeddings, got %d", expected, len(matrix))
		}
		for i, v := range matrix {
			if len(v) == 0 {
				return nil, fmt.Errorf("embedding %d is empty", i)
			}
		}
		return matrix, nil
	}

	return nil, fmt.Errorf("missing data/embeddings field: %s", truncateChars(string(trimmed), 250))
}

func decodeFloatVector(raw json.RawMessage) ([]float32, error) {
	var flat []float32
	if err := json.Unmarshal(raw, &flat); err == nil && len(flat) > 0 {
		return flat, nil
	}
	var nested [][]float32
	if err := json.Unmarshal(raw, &nested); err == nil && len(nested) > 0 && len(nested[0]) > 0 {
		return nested[0], nil
	}
	return nil, fmt.Errorf("invalid vector payload: %s", truncateChars(string(raw), 120))
}

// CosineSim returns the cosine similarity between two equal-length vectors, or
// 0 if either is empty, mismatched in length, or zero-norm.
func CosineSim(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		fa := float64(a[i])
		fb := float64(b[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}
