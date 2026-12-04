package processor

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"app/db"
	"app/pkg/whisperx"

	"github.com/stretchr/testify/require"
)

func TestTimingsAreWordLevel(t *testing.T) {
	text := "hello chat, this is fine"
	words := []whisperx.Timiing{{Text: "hello"}, {Text: "chat,"}, {Text: "this"}, {Text: "is"}, {Text: "fine"}}
	require.True(t, timingsAreWordLevel(words, text))

	// engine sentence segments: several words per timing -> not word-level
	require.False(t, timingsAreWordLevel([]whisperx.Timiing{{Text: "hello chat, this is fine"}}, text))
	// count matches but words differ (display != spoken) -> not word-level
	off := append([]whisperx.Timiing(nil), words...)
	off[1] = whisperx.Timiing{Text: "chat"}
	require.False(t, timingsAreWordLevel(off, text))
	require.False(t, timingsAreWordLevel(nil, text))
	require.False(t, timingsAreWordLevel(words, ""))
}

func TestAlignChunkWordsUsesEngineWords(t *testing.T) {
	s := &Service{} // no audio aligner configured: engine words must suffice
	logger := slog.Default()
	spoken := "hello chat again"
	engine := []whisperx.Timiing{
		{Text: "hello", Start: 100 * time.Millisecond, End: 400 * time.Millisecond},
		{Text: "chat", Start: 450 * time.Millisecond, End: 700 * time.Millisecond},
		{Text: "again", Start: 800 * time.Millisecond, End: 1200 * time.Millisecond},
	}

	words := s.alignChunkWords(context.Background(), logger, spoken, spoken, nil, 1500*time.Millisecond, 0, 1500*time.Millisecond, engine)
	require.Len(t, words, 3)
	require.Equal(t, trackWord{W: "chat", S: 450, E: 700}, words[1])

	// display masked (ASCII art placeholder) -> engine words ignored, interpolation as before
	masked := s.alignChunkWords(context.Background(), logger, spoken, "hello [art] again", nil, 1500*time.Millisecond, 0, 1500*time.Millisecond, engine)
	require.Len(t, masked, 3)
	require.NotEqual(t, int64(450), masked[1].S)

	// word count mismatch (engine split differently) -> interpolation, never a panic
	short := s.alignChunkWords(context.Background(), logger, spoken, spoken, nil, 1500*time.Millisecond, 0, 1500*time.Millisecond, engine[:2])
	require.Len(t, short, 3)
}

func TestChunkLocalWords(t *testing.T) {
	require.Nil(t, chunkLocalWords(nil, time.Second))
	got := chunkLocalWords([]whisperx.Timiing{{Text: "a", Start: 3 * time.Second, End: 3500 * time.Millisecond, Censored: true}}, 2*time.Second)
	require.Equal(t, time.Second, got[0].Start)
	require.Equal(t, 1500*time.Millisecond, got[0].End)
	require.True(t, got[0].Censored)
}

func TestCensoredWordsMaskedOnOverlay(t *testing.T) {
	s := &Service{}
	logger := slog.Default()
	spoken := "gain eagers now"
	engine := []whisperx.Timiing{
		{Text: "gain", Start: 100 * time.Millisecond, End: 300 * time.Millisecond, Censored: true},
		{Text: "eagers", Start: 300 * time.Millisecond, End: 700 * time.Millisecond, Censored: true},
		{Text: "now", Start: 750 * time.Millisecond, End: 1000 * time.Millisecond},
	}

	words := s.alignChunkWords(context.Background(), logger, spoken, spoken, nil, time.Second, 0, time.Second, engine)
	require.Len(t, words, 3)
	require.Equal(t, "(filtered)", words[0].W)
	require.Equal(t, "(filtered)", words[1].W)
	require.Equal(t, "now", words[2].W)
	require.Equal(t, "(filtered) (filtered) now", joinTrackWords(words))

	batch := wordsFromTimings(spoken, engine, time.Second)
	require.Equal(t, "(filtered)", batch[0].W)
	require.Equal(t, "(filtered)", batch[1].W)
	require.Equal(t, "now", batch[2].W)
}

func TestGlobalSwearsAllowsNormalArabicKoreanChinese(t *testing.T) {
	s := &Service{logger: slog.Default()}
	settings := &db.UserSettings{}
	clean := []string{
		"يا إلهي، شكراً جزيلاً لك",
		"مرحبا كيف حالك اليوم",
		"البث اليوم كان رائعا، شكرا لك",
		"세상에, 정말 감사합니다",
		"天哪，太感谢你了",
	}
	for _, text := range clean {
		require.Empty(t, s.regexSpans(settings, text), "unexpected regex hit on %q", text)
	}
	require.NotEmpty(t, s.regexSpans(settings, "يا نيجا"))
}
