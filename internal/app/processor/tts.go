package processor

import (
	"app/pkg/tools"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"app/db"
	"app/internal/app/conns"
	"app/pkg/ai"
	"app/pkg/archive"
	"app/pkg/artfilter"
	"app/pkg/ffmpeg"
	ttsprocessor "app/pkg/tts_processor"
	"app/pkg/whisperx"

	"github.com/google/uuid"
)

type audioMsg struct {
	Audio []byte `json:"audio"`
	MsgID string `json:"msg_id"`
}

type textMsg struct {
	Text  string `json:"text"`
	MsgID string `json:"msg_id"`
}

func textEvent(text string, msgID uuid.UUID) *conns.DataEvent {
	data, _ := json.Marshal(&textMsg{Text: text, MsgID: msgID.String()})

	return &conns.DataEvent{
		EventType: conns.EventTypeText,
		EventData: data,
	}
}

type skipMsg struct {
	MsgID   string `json:"msg_id"`
	Current bool   `json:"current"`
}

// skipEvent tells the overlay to drop in-flight events for the message;
// current=true additionally wipes the screen.
func skipEvent(msgID uuid.UUID, current bool) *conns.DataEvent {
	data, _ := json.Marshal(&skipMsg{MsgID: msgID.String(), Current: current})

	return &conns.DataEvent{
		EventType: conns.EventTypeSkip,
		EventData: data,
	}
}

// stripForTTS removes asterisks so the voice doesn't read out markdown bold or
// *action* stage directions ("asterisk asterisk"). Words are kept and the
// on-screen text is unaffected (callers pass the original separately to playTTS).
func stripForTTS(msg string) string {
	return strings.ReplaceAll(msg, "*", "")
}

func (s *Service) TTSWithTimings(ctx context.Context, msg string, refAudio []byte) ([]byte, []whisperx.Timiing, error) {
	text := stripForTTS(msg)

	ttsResult, ttsSegments, err := s.ttsEngine.TTS(ctx, text, refAudio)
	if err != nil {
		return nil, nil, err
	}

	// align against what the engine actually spoke: inline markers are
	// consumed inside the engine and absent from the audio
	alignText, _ := ai.ExtractEmotions(text)
	alignText, _ = ai.ExtractLanguage(alignText)

	// an engine with a code aligner already returned one timing per word
	// (index-tts --code_aligner, StyleTTS2): nothing left for the audio aligner
	if timingsAreWordLevel(ttsSegments, alignText) {
		return ttsResult, ttsSegments, nil
	}

	if wordTimings, err := s.alignWordTimings(ctx, alignText, ttsResult, ttsSegments); err != nil {
		s.logger.Warn("word alignment unavailable, keeping engine timings", "err", err)
	} else {
		ttsSegments = wordTimings
	}

	return ttsResult, ttsSegments, nil
}

// alignWordTimings upgrades the engine's sentence-level timings to word-level
// through the external alignment service. The aligner is optional
// infrastructure: on any failure callers keep the engine timings and the
// overlay degrades to sentence-sized reveals, so this must never fail a
// message — only return an error for the caller to log.
func (s *Service) alignWordTimings(ctx context.Context, text string, wavAudio []byte, segments []whisperx.Timiing) ([]whisperx.Timiing, error) {
	if s.whisper == nil {
		return nil, fmt.Errorf("aligner not configured")
	}

	words := strings.Fields(text)
	if len(words) == 0 {
		return nil, fmt.Errorf("no words to align")
	}

	audioLen, err := s.getAudioLength(ctx, wavAudio)
	if err != nil {
		return nil, fmt.Errorf("failed to get audio length: %w", err)
	}

	// the aligner caps audio length per transcript segment, so engine sentence
	// segments let long audio align where one whole-file segment is rejected;
	// they are only usable when their texts add up to the message word-for-word
	if !segmentsCoverWords(segments, words) {
		segments = []whisperx.Timiing{{Text: text, Start: 0, End: audioLen}}
	}

	// alignment sits on the play path; a stalled aligner must not hold back
	// audio when the sentence-timing fallback is one Warn away
	alignCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	timings, err := s.whisper.AlignSegments(alignCtx, segments, wavAudio)
	if err != nil {
		return nil, fmt.Errorf("failed to align: %w", err)
	}

	// the service contract is one timing per whitespace-split word, in order;
	// anything else would desync the prefix mapping in timingTextPrefixes
	if len(timings) != len(words) {
		return nil, fmt.Errorf("aligner returned %d timings for %d words", len(timings), len(words))
	}

	return timings, nil
}

// timingsAreWordLevel reports whether timings already are the per-word contract
// for text: one timing per whitespace-split word, same words, in order. Engine
// sentence segments (several words per timing) fail this and go to the aligner.
func timingsAreWordLevel(timings []whisperx.Timiing, text string) bool {
	words := strings.Fields(text)
	if len(words) == 0 || len(timings) != len(words) {
		return false
	}

	for i, w := range words {
		if timings[i].Text != w {
			return false
		}
	}

	return true
}

func segmentsCoverWords(segments []whisperx.Timiing, words []string) bool {
	if len(segments) == 0 {
		return false
	}

	i := 0
	for _, seg := range segments {
		for _, w := range strings.Fields(seg.Text) {
			if i >= len(words) || words[i] != w {
				return false
			}
			i++
		}
	}

	return i == len(words)
}

func (s *Service) ChatTTSWithTimings(ctx context.Context, msg string, refAudio []byte) ([]byte, []whisperx.Timiing, error) {
	ttsResult, ttsSegments, err := s.chatTTSEngine.TTS(ctx, stripForTTS(msg), refAudio)
	if err != nil {
		return nil, nil, err
	}

	return ttsResult, ttsSegments, nil
}

// playTTS plays finished batch audio through the overlay-v2 track protocol:
// one self-contained chunk frame on the audio socket, then track_done. Word
// timings ride in the chunk header; the overlay paints karaoke against its
// own audio clock, so no per-word events are needed anymore.
//
// track carries what the caller knows about the synthesis (engine, text,
// voice, timing); playback fills in the rest and records it.
func (s *Service) playTTS(ctx context.Context, logger *slog.Logger, eventWriter conns.EventWriter, audioWriter conns.AudioWriter, msg string, msdID uuid.UUID, audio []byte, textTimings []whisperx.Timiing, state *ProcessorState, userSettings *db.UserSettings, track archive.TTSTrack) (<-chan struct{}, error) {
	mp3Audio, err := s.ffmpeg.Ffmpeg2Mp3(ctx, audio, userSettings.DisableAudioNormalization)
	if err == nil {
		audio = mp3Audio
	} else {
		s.logger.Error("error converting audio to mp3", "err", err)
	}

	audio, err = s.cutTtsAudio(ctx, logger, userSettings, audio)
	if err != nil {
		s.logger.Warn("failed to cut TTS audio", "err", err)
	}

	if !userSettings.DisableAudioNormalization {
		audio, err = s.ffmpeg.NormalizeAudio(ctx, audio)
		if err != nil {
			return nil, fmt.Errorf("failed to normalize TTS audio: %w", err)
		}
	}

	audioLen, err := s.getAudioLength(ctx, audio)
	if err != nil {
		return nil, err
	}

	if len(textTimings) > 0 {
		textTimings[len(textTimings)-1].End = audioLen
	}

	// art is spoken but never shown; a masked display text no longer matches
	// the timings word-for-word, which wordsFromTimings degrades to
	// interpolation on its own
	displayMsg := artfilter.Detect(msg).Mask(msg, artPlaceholder)

	words := wordsFromTimings(displayMsg, textTimings, audioLen)
	if hasCensoredTiming(textTimings) && len(words) > 0 {
		displayMsg = joinTrackWords(words)
	}

	done := make(chan struct{})

	col := archive.FromContext(ctx)
	col.Go(func() {
		defer tools.LogPanic(logger, "play")
		defer close(done)

		trackID := uuid.New()
		var startTime time.Time

		track.AudioSec = audioLen.Seconds()
		track.Chunks = 1
		defer func() {
			var sent []byte
			if !startTime.IsZero() {
				track.PlayedSec = min(time.Since(startTime), audioLen).Seconds()
				sent = audio
			}
			s.archiveTrackAudio(ctx, logger, col, col.RecordTrack(track), trackID, sent)
		}()

		if state.IsSkipped(msdID) {
			track.Cut = archive.CutSkip
			return
		}

		eventWriter(trackMetaEvent(msdID, trackID, displayMsg))

		audioWriter(chunkFrame(&chunkHeader{
			MsgID:   msdID.String(),
			TrackID: trackID.String(),
			Seq:     0,
			DurMs:   audioLen.Milliseconds(),
			Text:    displayMsg,
			Words:   words,
		}, audio))

		audioWriter(trackDoneFrame(msdID, trackID, audioLen))

		startTime = time.Now()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				track.Cut = archive.CutAborted
				return
			case <-ticker.C:
				if state.IsSkipped(msdID) {
					eventWriter(skipEvent(msdID, true))
					track.Cut = archive.CutSkip
					return
				}

				if time.Since(startTime) > audioLen {
					return
				}
			}
		}
	})

	return done, nil
}

// timingTextPrefixes maps each timing to a cumulative prefix of the original
// message. Timing texts come back normalized from the TTS (case/punctuation
// differ from msg), so the split points are proportional to the timing texts'
// lengths, snapped forward to a word boundary. The last prefix is always the
// whole message.
func timingTextPrefixes(msg string, timings []whisperx.Timiing) []string {
	if len(timings) == 0 {
		return nil
	}

	msgRunes := []rune(msg)

	total := 0
	for _, t := range timings {
		total += len([]rune(t.Text))
	}

	prefixes := make([]string, len(timings))

	cum := 0
	pos := 0

	for i, t := range timings {
		cum += len([]rune(t.Text))

		if i == len(timings)-1 || total == 0 {
			pos = len(msgRunes)
		} else {
			target := len(msgRunes) * cum / total
			if target < pos {
				target = pos
			}
			for target < len(msgRunes) && msgRunes[target] != ' ' {
				target++
			}
			// include the boundary space: the cached overlay typewriter renders
			// only the first token of a prefix diff synchronously and re-paces
			// the rest at 200ms/word (cancelled by the next event). A diff that
			// starts with a space burns the synchronous slot on it, and with
			// word-level timings the next event lands within 200ms — the actual
			// word would be dropped from the screen permanently.
			for target < len(msgRunes) && msgRunes[target] == ' ' {
				target++
			}
			pos = target
		}

		prefixes[i] = string(msgRunes[:pos])
	}

	prefixes[len(prefixes)-1] = msg

	return prefixes
}

// universalVoiceCheck reports whether a short name selects a public character
// the streamer has not switched off.
func (s *Service) universalVoiceCheck(ctx context.Context, userSettings *db.UserSettings) func(string) bool {
	return func(voice string) bool {
		name := strings.TrimSpace(voice)
		if len(name) == 0 {
			return false
		}

		id, _, err := s.db.GetVoiceReferenceByShortName(ctx, name)

		return err == nil && !userSettings.CardDisabled(id)
	}
}

func (s *Service) lexUniversal(ctx context.Context, userSettings *db.UserSettings, msg string) []ttsprocessor.Token {
	checkVoice := s.universalVoiceCheck(ctx, userSettings)

	checkFilter := func(filter string) bool {
		if filter == "." {
			return true
		}

		if len(filter) == 0 {
			return false
		}

		if strings.EqualFold(filter, oldTTSFilter) {
			return true
		}

		if ai.IsEmotion(filter) {
			return true
		}

		if ai.IsLanguage(filter) {
			return true
		}

		if spec, ok := singSpec(filter); ok {
			if s.singer == nil {
				return false
			}
			if _, err := s.singer.ResolveMelody(ctx, spec); err != nil {
				if !errors.Is(err, ai.ErrUnknownMelody) {
					s.logger.Warn("melody lookup failed, tag stays literal", "err", err, "spec", spec)
				}
				return false
			}
			return true
		}

		v, err := strconv.Atoi(filter)
		if err != nil {
			return false
		}

		return v >= 1 && v < int(ffmpeg.FilterLast)
	}

	checkSfx := func(sfx string) bool {
		name := strings.TrimSpace(sfx)
		if len(name) == 0 {
			return false
		}

		if _, err := embeddedSFX.Open("sfx/" + name + ".mp3"); err != nil {
			return false
		}

		return true
	}

	return ttsprocessor.Lex(msg, checkVoice, checkFilter, checkSfx)
}

func limitSfx(actions []ttsprocessor.Action, userSettings *db.UserSettings) []ttsprocessor.Action {
	maxSfxCount := db.DefaultMaxSfxCount
	if userSettings.MaxSfxCount != nil {
		maxSfxCount = *userSettings.MaxSfxCount
	}

	sfxCount := 0
	var limitedActions []ttsprocessor.Action

	for _, action := range actions {
		if action.Sfx != "" && maxSfxCount != 0 {
			if sfxCount >= maxSfxCount {
				continue
			}
			sfxCount++
		}
		limitedActions = append(limitedActions, action)
	}

	return limitedActions
}

func (s *Service) playUniversalTTS(ctx context.Context, logger *slog.Logger, eventWriter conns.EventWriter, audioWriter conns.AudioWriter, actions []ttsprocessor.Action, msgID uuid.UUID, state *ProcessorState, userSettings *db.UserSettings) (<-chan struct{}, error) {
	synthStart := time.Now()
	combinedAudio, combinedText, combinedTimings, err := s.craftUniversalTTSAudio(ctx, logger, actions, userSettings)
	if err != nil {
		done := make(chan struct{})
		close(done)
		logger.Error("error crafting universal TTS audio", "err", err)
		return done, err
	}
	synthMs := int(time.Since(synthStart).Milliseconds())
	track := archive.TTSTrack{Engine: "universal", Text: combinedText, FirstChunkMs: synthMs, SynthMs: synthMs}

	return s.playTTS(ctx, logger, eventWriter, audioWriter, combinedText, msgID, combinedAudio, combinedTimings, state, userSettings, track)
}

// oldTTSFilter routes a segment through StyleTTS2 instead of IndexTTS.
const oldTTSFilter = "old"

// singFilter sings a segment: `{sing}` on a random melody, `{sing:NAME}` or
// `{sing:NUMBER}` on that one.
const singFilter = "sing"

type actionFilters struct {
	emotions     []string
	languages    []string
	audioFilters []string
	oldTTS       bool
	sing         bool
	melody       string
}

func singSpec(filter string) (spec string, ok bool) {
	name, spec, _ := strings.Cut(filter, ":")
	if !strings.EqualFold(name, singFilter) {
		return "", false
	}

	return spec, true
}

func parseFilters(filters []string) actionFilters {
	var r actionFilters
	for _, f := range filters {
		spec, isSing := singSpec(f)
		switch {
		case isSing:
			r.sing = true
			r.melody = spec
		case strings.EqualFold(f, oldTTSFilter):
			r.oldTTS = true
		case ai.IsEmotion(f):
			r.emotions = append(r.emotions, f)
		case ai.IsLanguage(f):
			r.languages = append(r.languages, strings.ToLower(f))
		default:
			r.audioFilters = append(r.audioFilters, f)
		}
	}

	return r
}

func (s *Service) getVoiceReference(ctx context.Context, logger *slog.Logger, voice string) (uuid.UUID, []byte, error) {
	if voice == "" {
		return uuid.Nil, nil, fmt.Errorf("empty voice")
	}
	logger.Debug("voice reference requested", "voice", voice)

	id, card, err := s.db.GetVoiceReferenceByShortName(ctx, voice)
	if err != nil {
		return uuid.Nil, nil, fmt.Errorf("failed to get voice reference for '%s': %w", voice, err)
	}

	return id, card.VoiceReference, nil
}
