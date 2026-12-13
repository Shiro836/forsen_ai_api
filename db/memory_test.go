package db

import (
	"encoding/json"
	"io/fs"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemorySettingsDefaults(t *testing.T) {
	var nilSettings *UserSettings
	assert.True(t, nilSettings.MemoryEnabled())

	var s UserSettings
	require.NoError(t, json.Unmarshal([]byte(`{}`), &s))
	assert.True(t, s.MemoryEnabled())
	assert.False(t, s.CrossCharMemory)
	assert.False(t, s.CrossStreamerMemory)

	require.NoError(t, json.Unmarshal([]byte(`{"disable_memory":true,"cross_char_memory":true,"cross_streamer_memory":true}`), &s))
	assert.False(t, s.MemoryEnabled())
	assert.True(t, s.CrossCharMemory)
	assert.True(t, s.CrossStreamerMemory)
}

func TestBuildListMemoryCandidatesQuery(t *testing.T) {
	chID := uuid.New()
	cardID := uuid.New()

	t.Run("same-card default limit", func(t *testing.T) {
		query, args, err := buildListMemoryCandidatesQuery(MemoryQueryFilter{
			ChannelID: chID,
			CardID:    &cardID,
		})
		require.NoError(t, err)
		assert.NotContains(t, query, "JOIN users")
		assert.Contains(t, query, "e.channel_id = $")
		assert.Contains(t, query, "e.card_id = $")
		assert.Contains(t, query, "ORDER BY e.created_at DESC, e.id DESC LIMIT 400")
		assert.Len(t, args, 2)
	})

	t.Run("cross-char ignores card filter", func(t *testing.T) {
		query, args, err := buildListMemoryCandidatesQuery(MemoryQueryFilter{
			ChannelID: chID,
			CardID:    &cardID,
			CrossChar: true,
			Limit:     50,
		})
		require.NoError(t, err)
		assert.NotContains(t, query, "e.card_id =")
		assert.Contains(t, query, "e.channel_id = $1")
		assert.Contains(t, query, "LIMIT 50")
		assert.Len(t, args, 1)
	})

	t.Run("cross-streamer enforces opt-in flag", func(t *testing.T) {
		query, args, err := buildListMemoryCandidatesQuery(MemoryQueryFilter{
			ChannelID:      chID,
			CardID:         &cardID,
			ViewerTwitchID: 42,
			CrossStreamer:  true,
			Limit:          100,
		})
		require.NoError(t, err)
		assert.Contains(t, query, "JOIN users u ON u.id = e.channel_id")
		assert.Contains(t, query, "u.data->>'cross_streamer_memory' = 'true'")
		assert.Contains(t, query, "e.channel_id <> $")
		assert.Contains(t, query, "e.viewer_twitch_id = $5")
		assert.Len(t, args, 5)
		assert.Equal(t, int64(42), args[4])
	})
}

func TestBuildPruneMemoryEpisodesQuery(t *testing.T) {
	chID := uuid.New()
	query, args, err := buildPruneMemoryEpisodesQuery(chID, 2000)
	require.NoError(t, err)
	assert.Contains(t, query, "DELETE FROM memory_episodes WHERE channel_id = $1 AND id IN (SELECT id FROM memory_episodes WHERE channel_id = $2 ORDER BY created_at DESC, id DESC OFFSET 2000)")
	assert.Len(t, args, 2)
}

func TestEscapeILIKE(t *testing.T) {
	assert.Equal(t, `%baj\_100\%\\x%`, escapeILIKE(`baj_100%\x`))
}

func TestMemoryMigrationEmbedded(t *testing.T) {
	data, err := fs.ReadFile(Migrations, MigrationsDir+"/020_memory.sql")
	require.NoError(t, err)
	assert.Contains(t, string(data), "CREATE TABLE IF NOT EXISTS memory_episodes")
	assert.Contains(t, string(data), "CREATE TABLE IF NOT EXISTS memory_viewer_profiles")
}
