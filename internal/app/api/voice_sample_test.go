package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"app/db"
	"app/pkg/ai"
	"app/pkg/whisperx"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type stubVoiceSampler struct {
	calls []string
}

func (s *stubVoiceSampler) TTSWithTimings(_ context.Context, msg string, _ []byte) ([]byte, []whisperx.Timiing, error) {
	s.calls = append(s.calls, msg)
	return []byte("WAV:" + msg), nil, nil
}

func (s *stubVoiceSampler) ChatTTSWithTimings(_ context.Context, msg string, _ []byte) ([]byte, []whisperx.Timiing, error) {
	return []byte("OLD:" + msg), nil, nil
}

func (s *stubVoiceSampler) ApplyFilters(_ context.Context, audio []byte, _ ...string) ([]byte, error) {
	return audio, nil
}

type stubVoiceRefProvider struct{}

func (stubVoiceRefProvider) GetVoiceReferenceByShortName(_ context.Context, _ string) (uuid.UUID, *db.CardData, error) {
	return uuid.New(), &db.CardData{VoiceReference: []byte("REF")}, nil
}

func TestVoiceSampleCacheGetLanguage(t *testing.T) {
	sampler := &stubVoiceSampler{}
	cache := NewVoiceSampleCache(sampler, stubVoiceRefProvider{})

	audio1, err := cache.GetLanguage(context.Background(), "les", "FR")
	require.NoError(t, err)
	audio2, err := cache.GetLanguage(context.Background(), "les", "fr")
	require.NoError(t, err)
	require.Equal(t, audio1, audio2)
	require.Len(t, sampler.calls, 1)

	clean, lang := ai.ExtractLanguage(sampler.calls[0])
	require.Equal(t, "fr", lang)
	expectedLang, ok := ai.LanguageByCode("fr")
	require.True(t, ok)
	require.Equal(t, expectedLang.SampleText, clean)

	_, err = cache.GetLanguage(context.Background(), "les", "xx")
	require.Error(t, err)
}

func TestLanguageSampleHandler(t *testing.T) {
	sampler := &stubVoiceSampler{}
	a := &API{voiceSamples: NewVoiceSampleCache(sampler, stubVoiceRefProvider{})}

	r := chi.NewRouter()
	r.Get("/languages/{code}/sample", a.languageSample)

	wBad := httptest.NewRecorder()
	r.ServeHTTP(wBad, httptest.NewRequest(http.MethodGet, "/languages/xx/sample", nil))
	require.Equal(t, http.StatusBadRequest, wBad.Code)

	wOK := httptest.NewRecorder()
	r.ServeHTTP(wOK, httptest.NewRequest(http.MethodGet, "/languages/tt/sample", nil))
	require.Equal(t, http.StatusOK, wOK.Code)
	require.Equal(t, "audio/wav", wOK.Header().Get("Content-Type"))
	require.NotEmpty(t, wOK.Body.Bytes())
}
