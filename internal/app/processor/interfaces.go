package processor

import (
	"context"

	"app/db"
	"app/internal/app/conns"
	"app/pkg/llm"
	"app/pkg/memory"
	"app/pkg/whisperx"
)

// InteractionHandler defines the interface for handling different types of interactions (AI, TTS, Universal).
type InteractionHandler interface {
	Handle(ctx context.Context, input InteractionInput, output conns.EventWriter) error
}

// InteractionInput contains all the necessary data for an interaction.
type InteractionInput struct {
	Requester    string
	TwitchUserID int
	Broadcaster  *db.User
	Message      string
	Character    *db.Card
	UserSettings *db.UserSettings
	MsgID        string // UUID as string

	// AudioWriter receives the overlay-v2 binary audio frames for this
	// interaction; control events keep going through the EventWriter
	AudioWriter conns.AudioWriter

	SkipLLMFilterFully bool
	SkipMemory         bool
	HandlerLabel       string

	State *ProcessorState
}

type LLMClient interface {
	Ask(ctx context.Context, prompt string) (string, error)
	AskChat(ctx context.Context, prompt string) (string, error)
	AskMessages(ctx context.Context, messages []llm.Message, attachments []llm.Attachment) (string, error)
}

// CharacterLLM builds a model's character/dialogue prompt in its own format and
// generates the reply. Each model (completion vs chat) implements it differently.
type CharacterLLM interface {
	CharacterReply(ctx context.Context, card *db.Card, requester, message string, images []llm.Attachment) (string, error)
	DialogueReply(ctx context.Context, card *db.Card, scenario string, history ...string) (string, error)
}

// DialogueLLM generates turns in an Agent Baj scene (and falls back to a
// standard single-character reply when only one character is detected).
type DialogueLLM interface {
	CharacterReply(ctx context.Context, card *db.Card, requester, message string, images []llm.Attachment) (string, error)
	DialogueScene(ctx context.Context, card *db.Card, in llm.DialogueInput) (string, error)
}

// MemoryCharacterLLM is optionally implemented by CharacterLLM and DialogueLLM
// backends that accept post-example memory context.
type MemoryCharacterLLM interface {
	CharacterReplyWithMemory(ctx context.Context, card *db.Card, requester, message string, images []llm.Attachment, mem *llm.MemoryContext) (string, error)
}

// Memory retrieves stream memory context and enqueues completed turns for
// background storage.
type Memory interface {
	Retrieve(ctx context.Context, req memory.RetrieveRequest) (memory.Context, error)
	EnqueueRecord(req memory.RecordRequest)
}

type TTSClient interface {
	TTS(ctx context.Context, text string, refAudio []byte) ([]byte, []whisperx.Timiing, error)
}

// Singer renders a universal TTS span as song. ResolveMelody validates the
// {sing:...} tag argument; a nil Singer leaves the tag as literal text.
type Singer interface {
	Sing(ctx context.Context, text, melody string, refAudio []byte) ([]byte, []whisperx.Timiing, error)
	ResolveMelody(ctx context.Context, spec string) (string, error)
}
