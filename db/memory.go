package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	defaultMemoryCandidatesLimit = 400
	defaultMemoryPanelLimit      = 100
)

type MemoryEpisode struct {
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
	Importance      float32
	LastUsedAt      *time.Time
	CreatedAt       time.Time
}

type MemoryViewerProfile struct {
	ChannelID      uuid.UUID
	CardID         uuid.UUID
	CardName       string
	ViewerTwitchID int64
	ViewerLogin    string
	Facts          []string
	TurnCount      int
	LastUsedAt     *time.Time
	UpdatedAt      time.Time
}

type MemoryQueryFilter struct {
	ChannelID      uuid.UUID
	CardID         *uuid.UUID
	CardIDs        []uuid.UUID
	ViewerTwitchID int64
	CrossChar      bool
	CrossStreamer  bool
	Limit          int
}

func (db *DB) InsertMemoryEpisode(ctx context.Context, ep *MemoryEpisode) (uuid.UUID, error) {
	importance := ep.Importance
	if importance <= 0 {
		importance = 1.0
	}

	var embedding []float32
	if len(ep.Embedding) > 0 {
		embedding = ep.Embedding
	}

	cols := []string{
		"channel_id", "card_id", "card_name", "viewer_twitch_id", "viewer_login",
		"handler", "user_msg", "ai_reply", "filtered_user_msg", "filtered_ai_reply",
		"filter_hit", "image_desc", "embedding", "importance", "last_used_at",
	}
	vals := []any{
		ep.ChannelID, ep.CardID, ep.CardName, ep.ViewerTwitchID, ep.ViewerLogin,
		ep.Handler, ep.UserMsg, ep.AIReply, ep.FilteredUserMsg, ep.FilteredAIReply,
		ep.FilterHit, ep.ImageDesc, embedding, importance, ep.LastUsedAt,
	}
	if !ep.CreatedAt.IsZero() {
		cols = append(cols, "created_at")
		vals = append(vals, ep.CreatedAt)
	}

	query, args, err := psql.Insert("memory_episodes").
		Columns(cols...).
		Values(vals...).
		Suffix("RETURNING id").
		ToSql()
	if err != nil {
		return uuid.Nil, fmt.Errorf("build insert memory episode query: %w", err)
	}

	var id uuid.UUID
	if err := db.QueryRow(ctx, query, args...).Scan(&id); err != nil {
		return uuid.Nil, fmt.Errorf("insert memory episode: %w", err)
	}

	return id, nil
}

func buildListMemoryCandidatesQuery(q MemoryQueryFilter) (string, []any, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultMemoryCandidatesLimit
	}

	sel := psql.Select(
		"e.id", "e.channel_id", "e.card_id", "e.card_name",
		"e.viewer_twitch_id", "e.viewer_login", "e.handler",
		"e.user_msg", "e.ai_reply", "e.filtered_user_msg", "e.filtered_ai_reply",
		"e.filter_hit", "e.image_desc", "e.embedding", "e.importance",
		"e.last_used_at", "e.created_at",
	).From("memory_episodes e")

	var localCond sq.Sqlizer
	switch {
	case !q.CrossChar && len(q.CardIDs) > 0:
		localCond = sq.Eq{"e.channel_id": q.ChannelID, "e.card_id": q.CardIDs}
	case !q.CrossChar && q.CardID != nil:
		localCond = sq.Eq{"e.channel_id": q.ChannelID, "e.card_id": *q.CardID}
	default:
		localCond = sq.Eq{"e.channel_id": q.ChannelID}
	}

	if q.CrossStreamer && q.CardID != nil {
		sel = sel.Join("users u ON u.id = e.channel_id").
			Where(sq.Or{
				localCond,
				sq.And{
					sq.Eq{"e.card_id": *q.CardID},
					sq.NotEq{"e.channel_id": q.ChannelID},
					sq.Expr("u.data->>'cross_streamer_memory' = 'true'"),
				},
			})
	} else {
		sel = sel.Where(localCond)
	}

	if q.ViewerTwitchID > 0 {
		sel = sel.Where(sq.Eq{"e.viewer_twitch_id": q.ViewerTwitchID})
	}

	return sel.
		OrderBy("e.created_at DESC", "e.id DESC").
		Limit(uint64(limit)).
		ToSql()
}

// ListMemoryCandidates returns newest episodes first within the requested
// channel/card/cross-streamer scope. Cross-streamer rows are included only from
// channels that explicitly opted into cross_streamer_memory.
func (db *DB) ListMemoryCandidates(ctx context.Context, q MemoryQueryFilter) ([]MemoryEpisode, error) {
	query, args, err := buildListMemoryCandidatesQuery(q)
	if err != nil {
		return nil, fmt.Errorf("build list memory candidates query: %w", err)
	}

	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list memory candidates: %w", err)
	}
	defer rows.Close()

	episodes := make([]MemoryEpisode, 0)
	for rows.Next() {
		var ep MemoryEpisode
		if err := rows.Scan(
			&ep.ID, &ep.ChannelID, &ep.CardID, &ep.CardName,
			&ep.ViewerTwitchID, &ep.ViewerLogin, &ep.Handler,
			&ep.UserMsg, &ep.AIReply, &ep.FilteredUserMsg, &ep.FilteredAIReply,
			&ep.FilterHit, &ep.ImageDesc, &ep.Embedding, &ep.Importance,
			&ep.LastUsedAt, &ep.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan memory candidate: %w", err)
		}
		episodes = append(episodes, ep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate memory candidates: %w", err)
	}

	return episodes, nil
}

func (db *DB) TouchMemoryEpisodesUsed(ctx context.Context, ids []uuid.UUID, usedAt time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	if usedAt.IsZero() {
		usedAt = time.Now().UTC()
	}

	query, args, err := psql.Update("memory_episodes").
		Set("last_used_at", usedAt).
		Where(sq.Eq{"id": ids}).
		ToSql()
	if err != nil {
		return fmt.Errorf("build touch memory episodes query: %w", err)
	}

	if _, err := db.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("touch memory episodes: %w", err)
	}

	return nil
}

// GetMemoryViewerProfile returns (nil, nil) when no profile exists yet. When
// crossChar is false it scopes strictly to (channelID, cardID, viewerTwitchID).
// When crossChar is true it merges up to 4 facts across the viewer's cards in
// the channel (prioritizing cardID) and reports the most recent last_used_at
// across all cards so switching characters does not bypass profile cooldown.
func (db *DB) GetMemoryViewerProfile(ctx context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64, crossChar bool) (*MemoryViewerProfile, error) {
	if !crossChar {
		query, args, err := psql.Select(
			"channel_id", "card_id", "viewer_twitch_id", "viewer_login", "facts", "turn_count", "last_used_at", "updated_at",
		).From("memory_viewer_profiles").
			Where(sq.Eq{"channel_id": channelID, "card_id": cardID, "viewer_twitch_id": viewerTwitchID}).
			ToSql()
		if err != nil {
			return nil, fmt.Errorf("build get viewer profile query: %w", err)
		}

		var (
			p        MemoryViewerProfile
			factsRaw []byte
		)
		err = db.QueryRow(ctx, query, args...).Scan(
			&p.ChannelID, &p.CardID, &p.ViewerTwitchID, &p.ViewerLogin, &factsRaw, &p.TurnCount, &p.LastUsedAt, &p.UpdatedAt,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("get viewer profile: %w", err)
		}

		if len(factsRaw) > 0 {
			if err := json.Unmarshal(factsRaw, &p.Facts); err != nil {
				return nil, fmt.Errorf("unmarshal viewer profile facts: %w", err)
			}
		}
		return &p, nil
	}

	query, args, err := psql.Select(
		"channel_id", "card_id", "viewer_twitch_id", "viewer_login", "facts", "turn_count", "last_used_at", "updated_at",
	).From("memory_viewer_profiles").
		Where(sq.Eq{"channel_id": channelID, "viewer_twitch_id": viewerTwitchID}).
		OrderBy("updated_at DESC").
		Limit(8).
		ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get cross-char viewer profile query: %w", err)
	}

	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("get cross-char viewer profile: %w", err)
	}
	defer rows.Close()

	var list []MemoryViewerProfile
	for rows.Next() {
		var (
			p        MemoryViewerProfile
			factsRaw []byte
		)
		if err := rows.Scan(
			&p.ChannelID, &p.CardID, &p.ViewerTwitchID, &p.ViewerLogin, &factsRaw, &p.TurnCount, &p.LastUsedAt, &p.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan cross-char viewer profile: %w", err)
		}
		if len(factsRaw) > 0 {
			if err := json.Unmarshal(factsRaw, &p.Facts); err != nil {
				return nil, fmt.Errorf("unmarshal viewer profile facts: %w", err)
			}
		}
		list = append(list, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate cross-char viewer profiles: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}

	merged := MemoryViewerProfile{
		ChannelID:      channelID,
		CardID:         cardID,
		ViewerTwitchID: viewerTwitchID,
		ViewerLogin:    list[0].ViewerLogin,
		UpdatedAt:      list[0].UpdatedAt,
	}
	seen := make(map[string]bool)
	addFacts := func(facts []string) {
		for _, f := range facts {
			key := strings.ToLower(strings.TrimSpace(f))
			if key == "" || seen[key] || len(merged.Facts) >= 4 {
				continue
			}
			seen[key] = true
			merged.Facts = append(merged.Facts, f)
		}
	}
	for _, p := range list {
		merged.TurnCount += p.TurnCount
		if p.LastUsedAt != nil && (merged.LastUsedAt == nil || p.LastUsedAt.After(*merged.LastUsedAt)) {
			ts := *p.LastUsedAt
			merged.LastUsedAt = &ts
		}
		if cardID != uuid.Nil && p.CardID == cardID {
			addFacts(p.Facts)
		}
	}
	for _, p := range list {
		if cardID != uuid.Nil && p.CardID == cardID {
			continue
		}
		addFacts(p.Facts)
	}
	return &merged, nil
}

func (db *DB) TouchMemoryViewerProfileUsed(ctx context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64, crossChar bool, usedAt time.Time) error {
	if viewerTwitchID <= 0 {
		return nil
	}
	if usedAt.IsZero() {
		usedAt = time.Now().UTC()
	}

	where := sq.Eq{"channel_id": channelID, "viewer_twitch_id": viewerTwitchID}
	if !crossChar && cardID != uuid.Nil {
		where["card_id"] = cardID
	}

	query, args, err := psql.Update("memory_viewer_profiles").
		Set("last_used_at", usedAt).
		Where(where).
		ToSql()
	if err != nil {
		return fmt.Errorf("build touch viewer profile query: %w", err)
	}

	if _, err := db.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("touch viewer profile: %w", err)
	}

	return nil
}

func (db *DB) ListMemoryViewerProfiles(ctx context.Context, channelID uuid.UUID, search string, limit int) ([]MemoryViewerProfile, error) {
	if limit <= 0 {
		limit = defaultMemoryPanelLimit
	}

	sel := psql.Select(
		"p.channel_id", "p.card_id", "COALESCE(c.name, '')", "p.viewer_twitch_id", "p.viewer_login", "p.facts", "p.turn_count", "p.last_used_at", "p.updated_at",
	).From("memory_viewer_profiles p").
		LeftJoin("char_cards c ON c.id = p.card_id").
		Where(sq.Eq{"p.channel_id": channelID})

	if term := strings.TrimSpace(search); term != "" {
		pat := escapeILIKE(term)
		sel = sel.Where(sq.Or{
			sq.Expr(`p.viewer_login ILIKE ? ESCAPE '\'`, pat),
			sq.Expr(`COALESCE(c.name, '') ILIKE ? ESCAPE '\'`, pat),
			sq.Expr(`p.facts::text ILIKE ? ESCAPE '\'`, pat),
		})
	}

	query, args, err := sel.
		OrderBy("p.updated_at DESC", "p.viewer_twitch_id ASC").
		Limit(uint64(limit)).
		ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list viewer profiles query: %w", err)
	}

	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list viewer profiles: %w", err)
	}
	defer rows.Close()

	profiles := make([]MemoryViewerProfile, 0)
	for rows.Next() {
		var (
			p        MemoryViewerProfile
			factsRaw []byte
		)
		if err := rows.Scan(
			&p.ChannelID, &p.CardID, &p.CardName, &p.ViewerTwitchID, &p.ViewerLogin, &factsRaw, &p.TurnCount, &p.LastUsedAt, &p.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan viewer profile: %w", err)
		}
		if len(factsRaw) > 0 {
			if err := json.Unmarshal(factsRaw, &p.Facts); err != nil {
				return nil, fmt.Errorf("unmarshal viewer profile facts: %w", err)
			}
		}
		profiles = append(profiles, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate viewer profiles: %w", err)
	}

	return profiles, nil
}

// ListMemoryEpisodesForPanel lists a channel's episodes without embeddings for
// fast control-panel rendering and search.
func (db *DB) ListMemoryEpisodesForPanel(ctx context.Context, channelID uuid.UUID, search string, limit int) ([]MemoryEpisode, error) {
	if limit <= 0 {
		limit = defaultMemoryPanelLimit
	}

	sel := psql.Select(
		"id", "channel_id", "card_id", "card_name",
		"viewer_twitch_id", "viewer_login", "handler",
		"user_msg", "ai_reply", "filtered_user_msg", "filtered_ai_reply",
		"filter_hit", "image_desc", "importance", "last_used_at", "created_at",
	).From("memory_episodes").
		Where(sq.Eq{"channel_id": channelID})

	if term := strings.TrimSpace(search); term != "" {
		pat := escapeILIKE(term)
		sel = sel.Where(sq.Or{
			sq.Expr(`viewer_login ILIKE ? ESCAPE '\'`, pat),
			sq.Expr(`card_name ILIKE ? ESCAPE '\'`, pat),
			sq.Expr(`filtered_user_msg ILIKE ? ESCAPE '\'`, pat),
			sq.Expr(`filtered_ai_reply ILIKE ? ESCAPE '\'`, pat),
			sq.Expr(`user_msg ILIKE ? ESCAPE '\'`, pat),
			sq.Expr(`ai_reply ILIKE ? ESCAPE '\'`, pat),
		})
	}

	query, args, err := sel.
		OrderBy("created_at DESC", "id DESC").
		Limit(uint64(limit)).
		ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list panel memory episodes query: %w", err)
	}

	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list panel memory episodes: %w", err)
	}
	defer rows.Close()

	episodes := make([]MemoryEpisode, 0)
	for rows.Next() {
		var ep MemoryEpisode
		if err := rows.Scan(
			&ep.ID, &ep.ChannelID, &ep.CardID, &ep.CardName,
			&ep.ViewerTwitchID, &ep.ViewerLogin, &ep.Handler,
			&ep.UserMsg, &ep.AIReply, &ep.FilteredUserMsg, &ep.FilteredAIReply,
			&ep.FilterHit, &ep.ImageDesc, &ep.Importance, &ep.LastUsedAt, &ep.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan panel memory episode: %w", err)
		}
		episodes = append(episodes, ep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate panel memory episodes: %w", err)
	}

	return episodes, nil
}

// UpsertMemoryViewerProfile writes a viewer's distilled facts. When TurnCount > 0
// it sets turn_count to that value; otherwise it atomically increments turn_count.
func (db *DB) UpsertMemoryViewerProfile(ctx context.Context, p *MemoryViewerProfile) error {
	facts := p.Facts
	if facts == nil {
		facts = []string{}
	}
	factsJSON, err := json.Marshal(facts)
	if err != nil {
		return fmt.Errorf("marshal viewer profile facts: %w", err)
	}

	insertTurns := p.TurnCount
	turnConflict := "turn_count = EXCLUDED.turn_count"
	if insertTurns <= 0 {
		insertTurns = 1
		turnConflict = "turn_count = memory_viewer_profiles.turn_count + 1"
	}

	query, args, err := psql.Insert("memory_viewer_profiles").
		Columns("channel_id", "card_id", "viewer_twitch_id", "viewer_login", "facts", "turn_count", "updated_at").
		Values(p.ChannelID, p.CardID, p.ViewerTwitchID, p.ViewerLogin, factsJSON, insertTurns, sq.Expr("NOW()")).
		Suffix(fmt.Sprintf(`ON CONFLICT (channel_id, card_id, viewer_twitch_id) DO UPDATE SET
			viewer_login = CASE WHEN EXCLUDED.viewer_login <> '' THEN EXCLUDED.viewer_login ELSE memory_viewer_profiles.viewer_login END,
			facts = EXCLUDED.facts,
			%s,
			updated_at = NOW()`, turnConflict)).
		ToSql()
	if err != nil {
		return fmt.Errorf("build upsert viewer profile query: %w", err)
	}

	if _, err := db.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("upsert viewer profile: %w", err)
	}

	return nil
}

func (db *DB) IncrementMemoryViewerTurnCount(ctx context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64, viewerLogin string) (int, error) {
	query, args, err := psql.Insert("memory_viewer_profiles").
		Columns("channel_id", "card_id", "viewer_twitch_id", "viewer_login", "turn_count", "updated_at").
		Values(channelID, cardID, viewerTwitchID, viewerLogin, 1, sq.Expr("NOW()")).
		Suffix(`ON CONFLICT (channel_id, card_id, viewer_twitch_id) DO UPDATE SET
			viewer_login = CASE WHEN EXCLUDED.viewer_login <> '' THEN EXCLUDED.viewer_login ELSE memory_viewer_profiles.viewer_login END,
			turn_count = memory_viewer_profiles.turn_count + 1,
			updated_at = NOW()
		RETURNING turn_count`).
		ToSql()
	if err != nil {
		return 0, fmt.Errorf("build increment viewer turn count query: %w", err)
	}

	var count int
	if err := db.QueryRow(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("increment viewer turn count: %w", err)
	}

	return count, nil
}

func (db *DB) DeleteMemoryEpisode(ctx context.Context, channelID, episodeID uuid.UUID) error {
	query, args, err := psql.Delete("memory_episodes").
		Where(sq.Eq{"channel_id": channelID, "id": episodeID}).
		ToSql()
	if err != nil {
		return fmt.Errorf("build delete memory episode query: %w", err)
	}

	if _, err := db.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("delete memory episode: %w", err)
	}

	return nil
}

func (db *DB) DeleteMemoryViewerProfile(ctx context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64) error {
	where := sq.Eq{"channel_id": channelID, "viewer_twitch_id": viewerTwitchID}
	if cardID != uuid.Nil {
		where["card_id"] = cardID
	}
	query, args, err := psql.Delete("memory_viewer_profiles").
		Where(where).
		ToSql()
	if err != nil {
		return fmt.Errorf("build delete viewer profile query: %w", err)
	}

	if _, err := db.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("delete viewer profile: %w", err)
	}

	return nil
}

func (db *DB) ClearChannelMemory(ctx context.Context, channelID uuid.UUID) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin clear channel memory tx: %w", err)
	}
	defer tx.Rollback(ctx)

	epQuery, epArgs, err := psql.Delete("memory_episodes").
		Where(sq.Eq{"channel_id": channelID}).
		ToSql()
	if err != nil {
		return fmt.Errorf("build clear memory episodes query: %w", err)
	}
	if _, err := tx.Exec(ctx, epQuery, epArgs...); err != nil {
		return fmt.Errorf("clear memory episodes: %w", err)
	}

	profQuery, profArgs, err := psql.Delete("memory_viewer_profiles").
		Where(sq.Eq{"channel_id": channelID}).
		ToSql()
	if err != nil {
		return fmt.Errorf("build clear viewer profiles query: %w", err)
	}
	if _, err := tx.Exec(ctx, profQuery, profArgs...); err != nil {
		return fmt.Errorf("clear viewer profiles: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit clear channel memory: %w", err)
	}

	return nil
}

func buildPruneMemoryEpisodesQuery(channelID uuid.UUID, maxPerChannel int) (string, []any, error) {
	excess := sq.Select("id").
		From("memory_episodes").
		Where(sq.Eq{"channel_id": channelID}).
		OrderBy("created_at DESC", "id DESC").
		Offset(uint64(maxPerChannel))

	return psql.Delete("memory_episodes").
		Where(sq.Eq{"channel_id": channelID}).
		Where(sq.Expr("id IN (?)", excess)).
		ToSql()
}

func (db *DB) PruneOldMemoryEpisodes(ctx context.Context, channelID uuid.UUID, maxPerChannel int) error {
	if maxPerChannel <= 0 {
		return nil
	}

	query, args, err := buildPruneMemoryEpisodesQuery(channelID, maxPerChannel)
	if err != nil {
		return fmt.Errorf("build prune memory episodes query: %w", err)
	}

	if _, err := db.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("prune memory episodes: %w", err)
	}

	return nil
}

func escapeILIKE(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return "%" + s + "%"
}
