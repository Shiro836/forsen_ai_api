// Package memory provides hybrid episodic and viewer-profile memory for live
// stream AI characters, pairing dense+lexical pre-retrieval with a guided-JSON
// router and asynchronous profile distillation.
package memory

import (
	"context"
	"encoding/json"
	"time"

	"app/pkg/llm"

	"github.com/google/uuid"
)

// Episode is a single stored viewer-character interaction. Both unfiltered and
// filtered text are retained so same-channel prompts preserve full context
// while cross-streamer retrieval never leaks another channel's filtered spans.
type Episode struct {
	ID              uuid.UUID
	ChannelID       uuid.UUID
	CardID          *uuid.UUID
	CardName        string
	ViewerTwitchID  int64
	ViewerLogin     string
	Handler         string
	UserMsg         string
	AIReply         string
	FilteredUserMsg string
	FilteredAIReply string
	FilterHit       bool
	ImageDesc       string
	Embedding       []float32
	Importance      float64
	CreatedAt       time.Time
	LastUsedAt      *time.Time
}

func (e Episode) effectiveTexts(forChannelID uuid.UUID) (userText, aiText string) {
	if e.ChannelID != forChannelID && e.FilterHit {
		return e.FilteredUserMsg, e.FilteredAIReply
	}
	userText = e.UserMsg
	if userText == "" {
		userText = e.FilteredUserMsg
	}
	aiText = e.AIReply
	if aiText == "" {
		aiText = e.FilteredAIReply
	}
	return userText, aiText
}

// ViewerProfile holds distilled durable facts and recurring bits for a single
// viewer within a channel.
type ViewerProfile struct {
	ChannelID      uuid.UUID
	CardID         uuid.UUID
	ViewerTwitchID int64
	ViewerLogin    string
	Facts          []string
	TurnCount      int
	LastUsedAt     *time.Time
	UpdatedAt      time.Time
}

// QueryFilter scopes candidate episodes fetched for retrieval.
type QueryFilter struct {
	ChannelID      uuid.UUID
	CardID         uuid.UUID
	CardIDs        []uuid.UUID
	ViewerTwitchID int64
	CrossChar      bool
	CrossStreamer  bool
	Limit          int
}

// Store is the persistence contract required by Service.
type Store interface {
	InsertEpisode(ctx context.Context, ep Episode) (uuid.UUID, error)
	ListCandidates(ctx context.Context, filter QueryFilter) ([]Episode, error)
	ListRecentChannelEpisodes(ctx context.Context, channelID uuid.UUID, limit int) ([]Episode, error)
	ListViewerEpisodes(ctx context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64, limit int) ([]Episode, error)
	TouchEpisodes(ctx context.Context, ids []uuid.UUID, usedAt time.Time) error
	PruneChannelEpisodes(ctx context.Context, channelID uuid.UUID, keep int) error
	GetViewerProfile(ctx context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64, crossChar bool) (*ViewerProfile, error)
	TouchViewerProfile(ctx context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64, crossChar bool, usedAt time.Time) error
	IncrementViewerTurnCount(ctx context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64, viewerLogin string) (int, error)
	UpsertViewerProfile(ctx context.Context, profile ViewerProfile) error
}

// GuidedClient runs a schema-constrained JSON chat completion; *oai.Client
// satisfies this interface.
type GuidedClient interface {
	AskGuided(ctx context.Context, messages []llm.Message, schema json.RawMessage, temperature float64) (string, error)
}

// RetrieveRequest describes the incoming viewer turn requesting memory context.
type RetrieveRequest struct {
	ChannelID        uuid.UUID
	BroadcasterLogin string
	CardID           uuid.UUID
	CardName         string
	CastCardIDs      []uuid.UUID
	CastNames        []string
	ViewerTwitchID   int64
	ViewerLogin      string
	Message          string
	HasImages        bool
	ImageDesc        string
	Attachments      []llm.Attachment
	Enabled          bool
	CrossChar        bool
	CrossStreamer    bool
}

// Context is the formatted memory payload to append after card MessageExamples
// so static prompt prefixes stay cached.
type Context struct {
	ExtraTurns     []llm.Message
	NotesBlock     string
	UserHeader     string
	UserMessage    string
	UsedEpisodeIDs []uuid.UUID
	ImageSummary   string
	IsInjection    bool
}

// RecordRequest is an unskipped completed turn submitted for async ingestion.
type RecordRequest struct {
	ChannelID       uuid.UUID
	CardID          *uuid.UUID
	CardName        string
	ViewerTwitchID  int64
	ViewerLogin     string
	Handler         string
	UserMsg         string
	AIReply         string
	FilteredUserMsg string
	FilteredAIReply string
	FilterHit       bool
	ImageDesc       string
}
