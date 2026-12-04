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
}
