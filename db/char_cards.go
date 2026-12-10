package db

import (
	"app/pkg/s3client"
	"app/pkg/tools"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/google/uuid"
)

type Card struct {
	ID uuid.UUID

	OwnerUserID      uuid.UUID
	OwnerTwitchLogin string

	Name        string
	Description string

	ShortCharName sql.NullString

	Public        bool
	Redeems       int
	TTSRedeems    int
	TrendingScore float64

	UpdatedAt time.Time
	CreatedAt time.Time

	ImageID string

	Data *CardData
}

// CharacterBasicInfo represents minimal character information for detection
type CharacterBasicInfo struct {
	ID          uuid.UUID
	Name        string
	ShortName   string
	Description string
}

type MessageExample struct {
	Request  string `json:"request"`
	Response string `json:"response"`
}

type CardData struct {
	Name            string           `json:"name"`
	Description     string           `json:"description"`
	Personality     string           `json:"personality"`
	MessageExamples []MessageExample `json:"message_examples"`
	FirstMessage    string           `json:"first_message"`
	SystemPrompt    string           `json:"system_prompt"`

	Image          []byte `json:"image"`
	VoiceReference []byte `json:"voice_reference"`

	ImageID string `json:"image_id,omitempty"`
	VoiceID string `json:"voice_id,omitempty"`
}

type PublicShortName struct {
	ID            uuid.UUID
	ShortCharName string
	Name          string
	Description   string
	Redeems       int
	TTSRedeems    int
	CreatedAt     time.Time
	TrendingScore float64
	ImageID       string
}

// GetCharImageID returns a stable identifier for the bytes behind a card's
// image: the S3 object id, or a content hash for images still inlined in the
// row. Empty when the card has no image.
func (db *DB) GetCharImageID(ctx context.Context, cardID uuid.UUID) (string, error) {
	var imageID string
	var hasInline bool
	err := db.QueryRow(ctx, `
		select
			coalesce(cc.data->>'image_id', ''),
			coalesce(cc.data->>'image', '') <> ''
		from char_cards cc
		where
			cc.id = $1
	`, cardID).Scan(&imageID, &hasInline)
	if err != nil {
		return "", fmt.Errorf("get char image id: %w", parseErr(err))
	}
	if imageID != "" || !hasInline {
		return imageID, nil
	}

	var data *CardData
	err = db.QueryRow(ctx, `
		select
			cc.data
		from char_cards cc
		where
			cc.id = $1
	`, cardID).Scan(&data)
	if err != nil {
		return "", fmt.Errorf("get char image id: %w", parseErr(err))
	}
	if data != nil && len(data.Image) > 0 {
		sum := sha256.Sum256(data.Image)
		return "inline-" + hex.EncodeToString(sum[:16]), nil
	}
	return "", nil
}

func (db *DB) GetCharImage(ctx context.Context, cardID uuid.UUID) ([]byte, error) {
	var data *CardData
	err := db.QueryRow(ctx, `
		select
			cc.data
		from char_cards cc
		where
			cc.id = $1
	`, cardID).Scan(&data)
	if err != nil {
		return nil, fmt.Errorf("get char image: %w", parseErr(err))
	}

	if data != nil && len(data.Image) == 0 && data.ImageID != "" && db.s3 != nil {
		rc, err := db.s3.GetObject(ctx, s3client.CharDataBucket, data.ImageID)
		if err == nil {
			b, rerr := io.ReadAll(rc)
			rc.Close()
			if rerr == nil {
				return b, nil
			}
		}
	}

	return data.Image, nil
}

func (db *DB) GetCharCardByID(ctx context.Context, userID uuid.UUID, cardID uuid.UUID) (*Card, error) {
	var card Card
	err := db.QueryRow(ctx, `
		select
			cc.id,
			cc.owner_user_id,
			cc.name,
			cc.description,
            cc.short_char_name,
			cc.public,
			cc.redeems,
			cc.tts_redeems,
			cc.updated_at,
			cc.data
		from char_cards cc
		where
			cc.id = $1
		and
			(cc.owner_user_id = $2 or cc.public = true)
	`, cardID, userID).Scan(
		&card.ID,
		&card.OwnerUserID,
		&card.Name,
		&card.Description,
		&card.ShortCharName,
		&card.Public,
		&card.Redeems,
		&card.TTSRedeems,
		&card.UpdatedAt,
		&card.Data,
	)
	if err != nil {
		return nil, fmt.Errorf("get char card by id: %w", parseErr(err))
	}

	card.CreatedAt = tools.UUIDToTime(card.ID)
	if card.Data != nil {
		card.ImageID = card.Data.ImageID
	}

	db.populateCardDataMedia(ctx, card.Data)

	return &card, nil
}

func (db *DB) GetCharCardByTwitchRewardNoPerms(ctx context.Context, twitchRewardID string) (*Card, TwitchRewardType, error) {
	var rewardType TwitchRewardType
	var card Card
	err := db.QueryRow(ctx, `
		select
			cc.id,
			cc.owner_user_id,
			cc.name,
			cc.description,
            cc.short_char_name,
			cc.public,
			cc.redeems,
			cc.tts_redeems,
			cc.updated_at,
			cc.data,
			rb.reward_type
		from char_cards cc join reward_buttons rb on cc.id = rb.card_id
		where
			rb.twitch_reward_id = $1
	`, twitchRewardID).Scan(
		&card.ID,
		&card.OwnerUserID,
		&card.Name,
		&card.Description,
		&card.ShortCharName,
		&card.Public,
		&card.Redeems,
		&card.TTSRedeems,
		&card.UpdatedAt,
		&card.Data,
		&rewardType,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to get char card: %w", parseErr(err))
	}

	card.CreatedAt = tools.UUIDToTime(card.ID)
	if card.Data != nil {
		card.ImageID = card.Data.ImageID
	}

	db.populateCardDataMedia(ctx, card.Data)

	return &card, rewardType, nil
}

func (db *DB) GetCharCardByTwitchReward(ctx context.Context, userID uuid.UUID, twitchRewardID string) (*Card, TwitchRewardType, error) {
	var rewardType TwitchRewardType
	var card Card
	err := db.QueryRow(ctx, `
		select
			cc.id,
			cc.owner_user_id,
			cc.name,
			cc.description,
            cc.short_char_name,
			cc.public,
			cc.redeems,
			cc.tts_redeems,
			cc.updated_at,
			cc.data,
			rb.reward_type
		from char_cards cc join reward_buttons rb on cc.id = rb.card_id
		where
			rb.twitch_reward_id = $1
			and (
				rb.user_id = $2
				or cc.public = true
			)
	`, twitchRewardID, userID).Scan(
		&card.ID,
		&card.OwnerUserID,
		&card.Name,
		&card.Description,
		&card.ShortCharName,
		&card.Public,
		&card.Redeems,
		&card.TTSRedeems,
		&card.UpdatedAt,
		&card.Data,
		&rewardType,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to get char card: %w", parseErr(err))
	}

	card.CreatedAt = tools.UUIDToTime(card.ID)
	if card.Data != nil {
		card.ImageID = card.Data.ImageID
	}

	db.populateCardDataMedia(ctx, card.Data)

	return &card, rewardType, nil
}

func (db *DB) InsertCharCard(ctx context.Context, card *Card) (uuid.UUID, error) {
	var cardID uuid.UUID

	// store media to s3 if configured
	dataForStore := *card.Data
	if db.s3 != nil && card.Data != nil {
		if len(card.Data.Image) > 0 {
			imgID := uuid.New().String()
			if err := db.s3.PutObject(ctx, s3client.CharDataBucket, imgID, bytes.NewReader(card.Data.Image), int64(len(card.Data.Image)), "application/octet-stream"); err != nil {
				return uuid.Nil, fmt.Errorf("upload image to s3: %w", err)
			}
			dataForStore.ImageID = imgID
			dataForStore.Image = nil
		}
		if len(card.Data.VoiceReference) > 0 {
			voiceID := uuid.New().String()
			if err := db.s3.PutObject(ctx, s3client.CharDataBucket, voiceID, bytes.NewReader(card.Data.VoiceReference), int64(len(card.Data.VoiceReference)), "application/octet-stream"); err != nil {
				return uuid.Nil, fmt.Errorf("upload voice to s3: %w", err)
			}
			dataForStore.VoiceID = voiceID
			dataForStore.VoiceReference = nil
		}
	}

	if err := db.QueryRow(ctx, `
		insert into char_cards (
			owner_user_id,
			name,
			description,
			public,
			data
		) values (
			$1,
			$2,
			$3,
			$4,
			$5
		)
		RETURNING id
    `, card.OwnerUserID, card.Name, card.Description, card.Public, &dataForStore).Scan(&cardID); err != nil {
		return uuid.Nil, fmt.Errorf("failed to insert char card: %w", err)
	}

	return cardID, nil
}

func (db *DB) UpdateCharCard(ctx context.Context, userID uuid.UUID, card *Card) error {
	// store media to s3 if configured
	dataForStore := *card.Data
	if db.s3 != nil && card.Data != nil {
		if len(card.Data.Image) > 0 {
			imgID := uuid.New().String()
			if err := db.s3.PutObject(ctx, s3client.CharDataBucket, imgID, bytes.NewReader(card.Data.Image), int64(len(card.Data.Image)), "application/octet-stream"); err != nil {
				return fmt.Errorf("upload image to s3: %w", err)
			}
			dataForStore.ImageID = imgID
			dataForStore.Image = nil
		}
		if len(card.Data.VoiceReference) > 0 {
			voiceID := uuid.New().String()
			if err := db.s3.PutObject(ctx, s3client.CharDataBucket, voiceID, bytes.NewReader(card.Data.VoiceReference), int64(len(card.Data.VoiceReference)), "application/octet-stream"); err != nil {
				return fmt.Errorf("upload voice to s3: %w", err)
			}
			dataForStore.VoiceID = voiceID
			dataForStore.VoiceReference = nil
		}
	}

	_, err := db.Exec(ctx, `
		update char_cards set
			name = $2,
			description = $3,
			public = $4,
			data = $5,
			updated_at = now()
		where
			id = $6
		and
			owner_user_id = $1
    `, userID, card.Name, card.Description, card.Public, &dataForStore, card.ID)
	if err != nil {
		return fmt.Errorf("failed to update char card: %w", err)
	}

	return nil
}

func (db *DB) DeleteCharCard(ctx context.Context, cardID int) error {
	_, err := db.Exec(ctx, `
		delete from char_cards where id = $1
	`, cardID)
	if err != nil {
		return fmt.Errorf("failed to delete char card: %w", err)
	}

	return nil
}

type CharCardSortBy int

const (
	SortByDefault CharCardSortBy = iota
	SortByName
	SortByRedeems
	SortByNewest
	SortByOldest
	SortByTrending
)

type GetChatCardsParams struct {
	ShowPublic bool
	SortBy     CharCardSortBy
}

func (db *DB) populateCardDataMedia(ctx context.Context, data *CardData) {
	if db.s3 == nil || data == nil {
		return
	}
	if len(data.Image) == 0 && data.ImageID != "" {
		if rc, err := db.s3.GetObject(ctx, s3client.CharDataBucket, data.ImageID); err == nil {
			if b, rerr := io.ReadAll(rc); rerr == nil {
				data.Image = b
			}
			rc.Close()
		}
	}
	if len(data.VoiceReference) == 0 && data.VoiceID != "" {
		if rc, err := db.s3.GetObject(ctx, s3client.CharDataBucket, data.VoiceID); err == nil {
			if b, rerr := io.ReadAll(rc); rerr == nil {
				data.VoiceReference = b
			}
			rc.Close()
		}
	}
}

const (
	trendingWindowDays    = 14
	trendingHalfLifeDays  = 4.0
	freshnessWindow       = 14 * 24 * time.Hour
	freshnessHalfLifeDays = 3.0
	freshnessAnchorQuant  = 0.90
)

func percentile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sorted := slices.Clone(vals)
	sort.Float64s(sorted)
	pos := p * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	return sorted[lo] + (pos-float64(lo))*(sorted[hi]-sorted[lo])
}

func freshnessBoost(now, createdAt time.Time, anchor float64) float64 {
	if createdAt.IsZero() {
		return 0
	}
	age := now.Sub(createdAt)
	if age < 0 {
		age = 0
	}
	if age > freshnessWindow {
		return 0
	}
	return anchor * math.Pow(0.5, (age.Hours()/24.0)/freshnessHalfLifeDays)
}

func applyCardFreshness(cards []*Card, now time.Time) {
	pubScores := make([]float64, 0, len(cards))
	for _, c := range cards {
		if c.Public {
			pubScores = append(pubScores, c.TrendingScore)
		}
	}
	anchor := max(1.0, percentile(pubScores, freshnessAnchorQuant))
	for _, c := range cards {
		c.TrendingScore += freshnessBoost(now, c.CreatedAt, anchor)
	}
}

func applyVoiceFreshness(voices []PublicShortName, now time.Time) {
	scores := make([]float64, len(voices))
	for i, v := range voices {
		scores[i] = v.TrendingScore
	}
	anchor := max(1.0, percentile(scores, freshnessAnchorQuant))
	for i := range voices {
		voices[i].TrendingScore += freshnessBoost(now, voices[i].CreatedAt, anchor)
	}
	sort.SliceStable(voices, func(i, j int) bool {
		a, b := voices[i], voices[j]
		if a.TrendingScore != b.TrendingScore {
			return a.TrendingScore > b.TrendingScore
		}
		popA, popB := a.Redeems+a.TTSRedeems, b.Redeems+b.TTSRedeems
		if popA != popB {
			return popA > popB
		}
		return strings.ToLower(a.ShortCharName) < strings.ToLower(b.ShortCharName)
	})
}

func recentStatsJoin() (string, []any) {
	sqlStr := `(
		select
			card_id,
			sum((ai_redeems + tts_redeems) * power(0.5::double precision, greatest(current_date - day, 0) / ?::double precision)) as score
		from char_card_daily_stats
		where day >= current_date - (?::int - 1)
		group by card_id
	) r on r.card_id = cc.id`
	return sqlStr, []any{trendingHalfLifeDays, trendingWindowDays}
}

func (db *DB) GetCharCards(ctx context.Context, userID uuid.UUID, params GetChatCardsParams) ([]*Card, error) {
	joinSQL, joinArgs := recentStatsJoin()

	visibility := sq.Or{sq.Eq{"cc.owner_user_id": userID}}
	if params.ShowPublic {
		visibility = append(visibility, sq.Eq{"cc.public": true})
	}

	builder := psql.Select(
		"cc.id",
		"cc.owner_user_id",
		"coalesce(u.twitch_login, '')",
		"cc.name",
		"cc.description",
		"cc.short_char_name",
		"cc.redeems",
		"cc.tts_redeems",
		"cc.public",
		"cc.updated_at",
		"coalesce(r.score, 0)::double precision",
		"coalesce(cc.data->>'image_id', '')",
	).
		From("char_cards cc").
		LeftJoin("users u on u.id = cc.owner_user_id").
		LeftJoin(joinSQL, joinArgs...).
		Where(visibility)

	switch params.SortBy {
	case SortByName:
		builder = builder.OrderBy("cc.name asc", "cc.id desc")
	case SortByRedeems:
		builder = builder.OrderBy("cc.redeems desc", "cc.id desc")
	case SortByNewest:
		builder = builder.OrderBy("cc.id desc")
	case SortByOldest:
		builder = builder.OrderBy("cc.id asc")
	case SortByTrending:
		builder = builder.OrderBy("coalesce(r.score, 0) desc", "(cc.redeems + cc.tts_redeems) desc", "cc.id desc")
	default:
		builder = builder.OrderBy("cc.id asc")
	}

	query, args, err := builder.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get char cards query: %w", err)
	}

	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to get char cards: %w", err)
	}
	defer rows.Close()

	var cards []*Card
	for rows.Next() {
		var card Card
		err := rows.Scan(
			&card.ID,
			&card.OwnerUserID,
			&card.OwnerTwitchLogin,
			&card.Name,
			&card.Description,
			&card.ShortCharName,
			&card.Redeems,
			&card.TTSRedeems,
			&card.Public,
			&card.UpdatedAt,
			&card.TrendingScore,
			&card.ImageID,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan char card: %w", err)
		}

		card.CreatedAt = tools.UUIDToTime(card.ID)

		cards = append(cards, &card)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to get char cards: %w", err)
	}

	applyCardFreshness(cards, time.Now())
	if params.SortBy == SortByTrending {
		sort.SliceStable(cards, func(i, j int) bool {
			a, b := cards[i], cards[j]
			if a.TrendingScore != b.TrendingScore {
				return a.TrendingScore > b.TrendingScore
			}
			if a.Redeems+a.TTSRedeems != b.Redeems+b.TTSRedeems {
				return a.Redeems+a.TTSRedeems > b.Redeems+b.TTSRedeems
			}
			return a.CreatedAt.After(b.CreatedAt)
		})
	}

	return cards, nil
}

func (db *DB) SetShortCharName(ctx context.Context, cardID uuid.UUID, shortName *string) error {
	var arg any
	if shortName == nil || strings.TrimSpace(*shortName) == "" {
		arg = nil
	} else {
		arg = strings.TrimSpace(*shortName)
	}

	_, err := db.Exec(ctx, `
        update char_cards set
            short_char_name = $2,
            updated_at = now()
        where id = $1
    `, cardID, arg)
	if err != nil {
		return fmt.Errorf("failed to set short_char_name for card %s: %w", cardID, err)
	}

	return nil
}

func (db *DB) IncrementCharRedeems(ctx context.Context, cardID uuid.UUID) error {
	_, err := db.Exec(ctx, `
		with upd as (
			update char_cards set
				redeems = redeems + 1,
				updated_at = now()
			where id = $1
			returning id
		)
		insert into char_card_daily_stats (card_id, day, ai_redeems)
		select id, current_date, 1 from upd
		on conflict (card_id, day) do update set
			ai_redeems = char_card_daily_stats.ai_redeems + 1
	`, cardID)
	if err != nil {
		return fmt.Errorf("failed to increment redeems for card %s: %w", cardID, err)
	}
	return nil
}

func (db *DB) IncrementCharTTSRedeems(ctx context.Context, cardID uuid.UUID) error {
	_, err := db.Exec(ctx, `
		with upd as (
			update char_cards set
				tts_redeems = tts_redeems + 1,
				updated_at = now()
			where id = $1
			returning id
		)
		insert into char_card_daily_stats (card_id, day, tts_redeems)
		select id, current_date, 1 from upd
		on conflict (card_id, day) do update set
			tts_redeems = char_card_daily_stats.tts_redeems + 1
	`, cardID)
	if err != nil {
		return fmt.Errorf("failed to increment tts_redeems for card %s: %w", cardID, err)
	}
	return nil
}

// UpsertCharCardDailyStats merges historical daily counts with GREATEST so
// backfills stay idempotent against live increments.
func (db *DB) UpsertCharCardDailyStats(ctx context.Context, cardID uuid.UUID, day time.Time, aiRedeems, ttsRedeems int) error {
	query, args, err := psql.Insert("char_card_daily_stats").
		Columns("card_id", "day", "ai_redeems", "tts_redeems").
		Values(cardID, sq.Expr("?::date", day.UTC().Format("2006-01-02")), aiRedeems, ttsRedeems).
		Suffix("on conflict (card_id, day) do update set ai_redeems = greatest(char_card_daily_stats.ai_redeems, excluded.ai_redeems), tts_redeems = greatest(char_card_daily_stats.tts_redeems, excluded.tts_redeems)").
		ToSql()
	if err != nil {
		return fmt.Errorf("build upsert char card daily stats: %w", err)
	}
	if _, err := db.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("upsert char card daily stats: %w", err)
	}
	return nil
}

func (db *DB) GetVoiceReferenceByShortName(ctx context.Context, shortName string) (uuid.UUID, *CardData, error) {
	shortName = strings.TrimSpace(shortName)
	if shortName == "" {
		return uuid.Nil, nil, fmt.Errorf("empty short_char_name")
	}

	shortName = strings.ToLower(shortName)

	var data *CardData
	var id uuid.UUID
	err := db.QueryRow(ctx, `
        select cc.id, cc.data
        from char_cards cc
        where lower(cc.short_char_name) = $1
          and cc.public = true
        limit 1
    `, shortName).Scan(&id, &data)
	if err != nil {
		return uuid.Nil, nil, fmt.Errorf("get voice by short name: %w", parseErr(err))
	}

	if data == nil {
		return uuid.Nil, nil, fmt.Errorf("no data for short_char_name '%s'", shortName)
	}

	db.populateCardDataMedia(ctx, data)

	return id, data, nil
}

func (db *DB) GetPublicShortNamedCards(ctx context.Context) ([]PublicShortName, error) {
	joinSQL, joinArgs := recentStatsJoin()

	query, args, err := psql.Select(
		"cc.id",
		"cc.short_char_name",
		"cc.name",
		"coalesce(cc.description, '')",
		"cc.redeems",
		"cc.tts_redeems",
		"coalesce(r.score, 0)::double precision",
		"coalesce(cc.data->>'image_id', '')",
	).
		From("char_cards cc").
		LeftJoin(joinSQL, joinArgs...).
		Where(sq.Eq{"cc.public": true}).
		Where("cc.short_char_name is not null").
		Where("length(trim(cc.short_char_name)) > 0").
		OrderBy("coalesce(r.score, 0) desc", "(cc.redeems + cc.tts_redeems) desc", "cc.short_char_name asc").
		ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get public short named cards: %w", err)
	}

	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("get public short named cards: %w", err)
	}
	defer rows.Close()

	var out []PublicShortName
	for rows.Next() {
		var rec PublicShortName
		if err := rows.Scan(
			&rec.ID,
			&rec.ShortCharName,
			&rec.Name,
			&rec.Description,
			&rec.Redeems,
			&rec.TTSRedeems,
			&rec.TrendingScore,
			&rec.ImageID,
		); err != nil {
			return nil, fmt.Errorf("scan public short named cards: %w", err)
		}
		rec.CreatedAt = tools.UUIDToTime(rec.ID)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate public short named cards: %w", err)
	}

	applyVoiceFreshness(out, time.Now())
	return out, nil
}

// GetAllCharacterBasicInfo returns basic info for all public characters for detection.
func (db *DB) GetAllCharacterBasicInfo(ctx context.Context) ([]CharacterBasicInfo, error) {
	return db.GetAvailableCharactersBasicInfo(ctx, uuid.Nil)
}

// GetAvailableCharactersBasicInfo returns basic info for all public characters
// plus any private characters owned by userID (when non-nil).
func (db *DB) GetAvailableCharactersBasicInfo(ctx context.Context, userID uuid.UUID) ([]CharacterBasicInfo, error) {
	q := sq.StatementBuilder.PlaceholderFormat(sq.Dollar).
		Select(
			"id",
			"name",
			"coalesce(short_char_name, '')",
			"coalesce(description, '')",
		).
		From("char_cards").
		OrderBy("name asc")
	if userID != uuid.Nil {
		q = q.Where(sq.Or{sq.Eq{"public": true}, sq.Eq{"owner_user_id": userID}})
	} else {
		q = q.Where(sq.Eq{"public": true})
	}

	sqlStr, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build available character basic info query: %w", err)
	}

	rows, err := db.Query(ctx, sqlStr, args...)
	if err != nil {
		return nil, fmt.Errorf("get available character basic info: %w", err)
	}
	defer rows.Close()

	var out []CharacterBasicInfo
	for rows.Next() {
		var char CharacterBasicInfo
		if err := rows.Scan(&char.ID, &char.Name, &char.ShortName, &char.Description); err != nil {
			return nil, fmt.Errorf("scan character basic info: %w", err)
		}
		out = append(out, char)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate character basic info: %w", err)
	}
	return out, nil
}
