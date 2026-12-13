package memory

import (
	"time"

	"app/pkg/llm"
)

// Config configures the memory service's embedding server, auxiliary LLM, and
// optional llama-server slots URL used to pace background distillation.
type Config struct {
	EmbedURL     string        `yaml:"embed_url"`
	EmbedModel   string        `yaml:"embed_model"`
	EmbedTimeout time.Duration `yaml:"embed_timeout"`
	// When LLM.URL is empty, callers reuse the shared local filter LLM.
	LLM      llm.Config `yaml:"llm"`
	SlotsURL string     `yaml:"slots_url"`
}
