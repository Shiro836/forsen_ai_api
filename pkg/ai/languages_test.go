package ai_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"app/pkg/ai"

	"github.com/stretchr/testify/require"
)

func TestLanguagesInventory(t *testing.T) {
	t.Parallel()

	require.Len(t, ai.Languages, 41)

	seen := make(map[string]bool, len(ai.Languages))
	for _, lang := range ai.Languages {
		require.NotEmpty(t, lang.Code)
		require.NotEmpty(t, lang.Name)
		require.NotEmpty(t, lang.SampleText)
		require.False(t, seen[lang.Code], "duplicate language code %q", lang.Code)
		seen[lang.Code] = true
		require.True(t, ai.IsLanguage(lang.Code))
		require.False(t, ai.IsEmotion(lang.Code), "language %q collides with emotion", lang.Code)
	}

	require.True(t, ai.IsLanguage("FR"))
	require.True(t, ai.IsLanguage("tt"))
	require.False(t, ai.IsLanguage("xx"))
	require.False(t, ai.IsLanguage(""))
}

func TestInsertExtractLanguage(t *testing.T) {
	t.Parallel()

	text, lang := ai.ExtractLanguage(ai.InsertLanguage("bonjour", "FR"))
	require.Equal(t, "bonjour", text)
	require.Equal(t, "fr", lang)

	require.Equal(t, "hello", ai.InsertLanguage("hello", ""))
	require.Equal(t, "hello", ai.InsertLanguage("hello", "xx"))

	plain, lang := ai.ExtractLanguage("just plain text")
	require.Equal(t, "just plain text", plain)
	require.Empty(t, lang)
}

func TestEmotionAndLanguageMarkersOrderIndependent(t *testing.T) {
	t.Parallel()

	langFirst := ai.InsertLanguage(ai.InsertEmotions("bonjour", []string{"angry", "sad"}), "fr")
	emoFirst := ai.InsertEmotions(ai.InsertLanguage("bonjour", "fr"), []string{"angry", "sad"})

	for _, combined := range []string{langFirst, emoFirst} {
		t1, emos := ai.ExtractEmotions(combined)
		t2, lang := ai.ExtractLanguage(t1)
		require.Equal(t, "bonjour", t2)
		require.Equal(t, []string{"angry", "sad"}, emos)
		require.Equal(t, "fr", lang)

		t3, lang2 := ai.ExtractLanguage(combined)
		t4, emos2 := ai.ExtractEmotions(t3)
		require.Equal(t, "bonjour", t4)
		require.Equal(t, []string{"angry", "sad"}, emos2)
		require.Equal(t, "fr", lang2)
	}
}

func TestIndexTTSEngineTTSLanguageAndEmotions(t *testing.T) {
	t.Parallel()

	var observed map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &observed))

		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"audio":         []byte("FAKEAUDIO"),
			"sampling_rate": 22050,
			"segments":      []map[string]any{{"text": "bonjour", "start": 0.0, "end": 0.8}},
		})
	}))
	defer srv.Close()

	client := ai.NewIndexTTSClient(srv.Client(), &ai.IndexTTSConfig{URL: srv.URL})
	engine := ai.NewIndexTTSEngine(client, nil)

	tagged := ai.InsertLanguage(ai.InsertEmotions("bonjour", []string{"happy"}), "fr")
	_, _, err := engine.TTS(context.Background(), tagged, []byte("FAKE_REF"))
	require.NoError(t, err)
	require.Equal(t, "bonjour", observed["text"])
	require.Equal(t, "fr", observed["language"])
	require.EqualValues(t, ai.EmoControlMethodVector, observed["emo_control_method"])

	observed = nil
	_, _, err = engine.TTS(context.Background(), "plain text", []byte("FAKE_REF"))
	require.NoError(t, err)
	_, hasLang := observed["language"]
	require.False(t, hasLang)
	_, hasWeights := observed["accent_weights"]
	require.False(t, hasWeights)

	// Stacked same language: {ru}{ru}{ru} -> language="ru", accent_weights={"ru": 6.0}
	observed = nil
	stacked := ai.InsertLanguages("hello friend", []string{"ru", "ru", "ru"})
	_, _, err = engine.TTS(context.Background(), stacked, []byte("FAKE_REF"))
	require.NoError(t, err)
	require.Equal(t, "hello friend", observed["text"])
	require.Equal(t, "ru", observed["language"])
	require.Equal(t, map[string]any{"ru": 6.0}, observed["accent_weights"])

	// Mixed languages: {fr}{fr}{ru} -> language="ru", accent_weights={"fr": 4.0, "ru": 2.0}
	observed = nil
	mixed := ai.InsertLanguages("hello friend", []string{"fr", "fr", "ru"})
	_, _, err = engine.TTS(context.Background(), mixed, []byte("FAKE_REF"))
	require.NoError(t, err)
	require.Equal(t, "ru", observed["language"])
	require.Equal(t, map[string]any{"fr": 4.0, "ru": 2.0}, observed["accent_weights"])
}

func TestAccentWeightsStackingAndMixing(t *testing.T) {
	t.Parallel()

	// Single tag: no steering boost
	require.Nil(t, ai.AccentWeights([]string{"ru"}))
	require.Nil(t, ai.AccentWeights([]string{"en", "en"}))

	// Stacking same language: 2 -> 3.0, 3+ -> 6.0 (capped)
	require.Equal(t, map[string]float64{"ru": 3.0}, ai.AccentWeights([]string{"ru", "ru"}))
	require.Equal(t, map[string]float64{"ru": 6.0}, ai.AccentWeights([]string{"ru", "ru", "ru"}))
	require.Equal(t, map[string]float64{"ru": 6.0}, ai.AccentWeights([]string{"ru", "ru", "ru", "ru"}))

	// Mixing languages: each tag contributes 3.0, scaled proportionally so total <= 6.0
	require.Equal(t, map[string]float64{"fr": 3.0, "ru": 3.0}, ai.AccentWeights([]string{"fr", "ru"}))

	mix21 := ai.AccentWeights([]string{"fr", "fr", "ru"})
	require.InDelta(t, 4.0, mix21["fr"], 1e-9)
	require.InDelta(t, 2.0, mix21["ru"], 1e-9)

	mix3 := ai.AccentWeights([]string{"fr", "ru", "de"})
	require.InDelta(t, 2.0, mix3["fr"], 1e-9)
	require.InDelta(t, 2.0, mix3["ru"], 1e-9)
	require.InDelta(t, 2.0, mix3["de"], 1e-9)
}
