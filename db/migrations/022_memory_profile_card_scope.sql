ALTER TABLE memory_viewer_profiles
    ADD COLUMN IF NOT EXISTS card_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';

ALTER TABLE memory_viewer_profiles
    DROP CONSTRAINT IF EXISTS memory_viewer_profiles_pkey;

ALTER TABLE memory_viewer_profiles
    ADD PRIMARY KEY (channel_id, card_id, viewer_twitch_id);

CREATE INDEX IF NOT EXISTS memory_viewer_profiles_channel_viewer_idx
    ON memory_viewer_profiles (channel_id, viewer_twitch_id, updated_at DESC);
