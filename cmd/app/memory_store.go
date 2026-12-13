package main

import (
	"context"
	"time"

	"app/db"
	"app/pkg/memory"

	"github.com/google/uuid"
)

type memoryStoreAdapter struct {
	db *db.DB
}

func (a *memoryStoreAdapter) InsertEpisode(ctx context.Context, ep memory.Episode) (uuid.UUID, error) {
	return a.db.InsertMemoryEpisode(ctx, &db.MemoryEpisode{
		ID:              ep.ID,
		ChannelID:       ep.ChannelID,
		CardID:          ep.CardID,
		CardName:        ep.CardName,
		ViewerTwitchID:  ep.ViewerTwitchID,
		ViewerLogin:     ep.ViewerLogin,
		Handler:         ep.Handler,
		UserMsg:         ep.UserMsg,
		AIReply:         ep.AIReply,
		FilteredUserMsg: ep.FilteredUserMsg,
		FilteredAIReply: ep.FilteredAIReply,
		FilterHit:       ep.FilterHit,
		ImageDesc:       ep.ImageDesc,
		Embedding:       ep.Embedding,
		Importance:      float32(ep.Importance),
		LastUsedAt:      ep.LastUsedAt,
		CreatedAt:       ep.CreatedAt,
	})
}

func (a *memoryStoreAdapter) ListCandidates(ctx context.Context, filter memory.QueryFilter) ([]memory.Episode, error) {
	var cardID *uuid.UUID
	if filter.CardID != uuid.Nil {
		id := filter.CardID
		cardID = &id
	}
	// Omit ViewerTwitchID so the candidate pool includes both the viewer's own
	// history and recent room context from other viewers.
	rows, err := a.db.ListMemoryCandidates(ctx, db.MemoryQueryFilter{
		ChannelID:     filter.ChannelID,
		CardID:        cardID,
		CrossChar:     filter.CrossChar,
		CrossStreamer: filter.CrossStreamer,
		Limit:         filter.Limit,
	})
	if err != nil {
		return nil, err
	}
	return fromDBEpisodes(rows), nil
}

func (a *memoryStoreAdapter) ListRecentChannelEpisodes(ctx context.Context, channelID uuid.UUID, limit int) ([]memory.Episode, error) {
	rows, err := a.db.ListMemoryCandidates(ctx, db.MemoryQueryFilter{
		ChannelID: channelID,
		CrossChar: true,
		Limit:     limit,
	})
	if err != nil {
		return nil, err
	}
	return fromDBEpisodes(rows), nil
}

func (a *memoryStoreAdapter) ListViewerEpisodes(ctx context.Context, channelID uuid.UUID, viewerTwitchID int64, limit int) ([]memory.Episode, error) {
	rows, err := a.db.ListMemoryCandidates(ctx, db.MemoryQueryFilter{
		ChannelID:      channelID,
		ViewerTwitchID: viewerTwitchID,
		CrossChar:      true,
		Limit:          limit,
	})
	if err != nil {
		return nil, err
	}
	return fromDBEpisodes(rows), nil
}

func (a *memoryStoreAdapter) TouchEpisodes(ctx context.Context, ids []uuid.UUID, usedAt time.Time) error {
	return a.db.TouchMemoryEpisodesUsed(ctx, ids, usedAt)
}

func (a *memoryStoreAdapter) PruneChannelEpisodes(ctx context.Context, channelID uuid.UUID, keep int) error {
	return a.db.PruneOldMemoryEpisodes(ctx, channelID, keep)
}

func (a *memoryStoreAdapter) GetViewerProfile(ctx context.Context, channelID uuid.UUID, viewerTwitchID int64) (*memory.ViewerProfile, error) {
	p, err := a.db.GetMemoryViewerProfile(ctx, channelID, viewerTwitchID)
	if err != nil || p == nil {
		return nil, err
	}
	return &memory.ViewerProfile{
		ChannelID:      p.ChannelID,
		ViewerTwitchID: p.ViewerTwitchID,
		ViewerLogin:    p.ViewerLogin,
		Facts:          p.Facts,
		TurnCount:      p.TurnCount,
		LastUsedAt:     p.LastUsedAt,
		UpdatedAt:      p.UpdatedAt,
	}, nil
}

func (a *memoryStoreAdapter) TouchViewerProfile(ctx context.Context, channelID uuid.UUID, viewerTwitchID int64, usedAt time.Time) error {
	return a.db.TouchMemoryViewerProfileUsed(ctx, channelID, viewerTwitchID, usedAt)
}

func (a *memoryStoreAdapter) IncrementViewerTurnCount(ctx context.Context, channelID uuid.UUID, viewerTwitchID int64, viewerLogin string) (int, error) {
	return a.db.IncrementMemoryViewerTurnCount(ctx, channelID, viewerTwitchID, viewerLogin)
}

func (a *memoryStoreAdapter) UpsertViewerProfile(ctx context.Context, profile memory.ViewerProfile) error {
	return a.db.UpsertMemoryViewerProfile(ctx, &db.MemoryViewerProfile{
		ChannelID:      profile.ChannelID,
		ViewerTwitchID: profile.ViewerTwitchID,
		ViewerLogin:    profile.ViewerLogin,
		Facts:          profile.Facts,
		TurnCount:      profile.TurnCount,
		UpdatedAt:      profile.UpdatedAt,
	})
}

func fromDBEpisodes(rows []db.MemoryEpisode) []memory.Episode {
	out := make([]memory.Episode, len(rows))
	for i, r := range rows {
		out[i] = memory.Episode{
			ID:              r.ID,
			ChannelID:       r.ChannelID,
			CardID:          r.CardID,
			CardName:        r.CardName,
			ViewerTwitchID:  r.ViewerTwitchID,
			ViewerLogin:     r.ViewerLogin,
			Handler:         r.Handler,
			UserMsg:         r.UserMsg,
			AIReply:         r.AIReply,
			FilteredUserMsg: r.FilteredUserMsg,
			FilteredAIReply: r.FilteredAIReply,
			FilterHit:       r.FilterHit,
			ImageDesc:       r.ImageDesc,
			Embedding:       r.Embedding,
			Importance:      float64(r.Importance),
			CreatedAt:       r.CreatedAt,
			LastUsedAt:      r.LastUsedAt,
		}
	}
	return out
}
