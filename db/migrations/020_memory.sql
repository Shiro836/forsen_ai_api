CREATE TABLE IF NOT EXISTS memory_episodes (
    id                UUID PRIMARY KEY DEFAULT uuid_generate_v7(),
    channel_id        UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    card_id           UUID REFERENCES char_cards(id) ON DELETE SET NULL,
    card_name         TEXT NOT NULL,
    viewer_twitch_id  BIGINT NOT NULL DEFAULT 0,
    viewer_login      TEXT NOT NULL DEFAULT '',
    handler           TEXT NOT NULL,
    user_msg          TEXT NOT NULL,
    ai_reply          TEXT NOT NULL,
    filtered_user_msg TEXT NOT NULL DEFAULT '',
    filtered_ai_reply TEXT NOT NULL DEFAULT '',
    filter_hit        BOOLEAN NOT NULL DEFAULT FALSE,
    image_desc        TEXT NOT NULL DEFAULT '',
    embedding         REAL[],
    importance        REAL NOT NULL DEFAULT 1.0,
    last_used_at      TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_memory_episodes_channel_created
    ON memory_episodes (channel_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_memory_episodes_channel_card_created
    ON memory_episodes (channel_id, card_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_memory_episodes_channel_viewer_created
    ON memory_episodes (channel_id, viewer_twitch_id, created_at DESC)
    WHERE viewer_twitch_id > 0;
CREATE INDEX IF NOT EXISTS idx_memory_episodes_card_created
    ON memory_episodes (card_id, created_at DESC)
    WHERE card_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS memory_viewer_profiles (
    channel_id        UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    viewer_twitch_id  BIGINT NOT NULL,
    viewer_login      TEXT NOT NULL DEFAULT '',
    facts             JSONB NOT NULL DEFAULT '[]'::jsonb,
    turn_count        INT NOT NULL DEFAULT 0,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (channel_id, viewer_twitch_id)
);
