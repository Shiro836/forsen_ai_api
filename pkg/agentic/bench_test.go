//go:build integration

package agentic_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"app/db"
	"app/pkg/agentic"
	"app/pkg/llm"
	"app/pkg/oai"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Benchmark harness for Agent Baj (detector, planner, dialogue generation).
//
// Env knobs:
//   AGENTIC_LLM_URL    base URL for llama-server (default: cfg.FilterLLM.URL or http://127.0.0.1:3334)
//   AGENTIC_MODEL      model name (default: qwen36-hauhau)
//   AGENTIC_CARDS_FILE path to JSON snapshot of prod char_cards (falls back to cfg.DB)
//   AGENTIC_MAX_TURNS  max turns per dialogue (default: 10)
//   AGENTIC_OUT        optional JSONL output path for full transcripts + judge scores
//   GEMINI_API_KEY     AI Studio key for gemini-4-hydrogen judge (also loaded from .env)
//   AGENTIC_NO_JUDGE   set to 1 to skip Gemini judge calls

type snapshotCard struct {
	ID          uuid.UUID   `json:"id"`
	Name        string      `json:"name"`
	ShortName   string      `json:"short_name"`
	Description string      `json:"description"`
	Data        db.CardData `json:"data"`
}

func loadBenchEnv(t *testing.T) (llmBaseURL, model string, geminiKey string) {
	t.Helper()
	// Load .env from repo root if present (without clobbering existing env vars).
	for _, p := range []string{"../../.env", ".env"} {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			if os.Getenv(k) == "" {
				_ = os.Setenv(k, v)
			}
		}
		f.Close()
		break
	}

	llmBaseURL = strings.TrimRight(os.Getenv("AGENTIC_LLM_URL"), "/")
	if llmBaseURL == "" {
		if testCfg != nil && testCfg.LLM2.URL != "" {
			llmBaseURL = strings.TrimRight(testCfg.LLM2.URL, "/")
		} else {
			llmBaseURL = "http://127.0.0.1:3334"
		}
	}
	model = os.Getenv("AGENTIC_MODEL")
	if model == "" {
		if testCfg != nil && testCfg.LLM2.Model != "" {
			model = testCfg.LLM2.Model
		} else {
			model = "qwen36-hauhau"
		}
	}
	geminiKey = os.Getenv("GEMINI_API_KEY")
	return llmBaseURL, model, geminiKey
}

func loadBenchCards(t *testing.T) ([]db.CharacterBasicInfo, map[uuid.UUID]*db.Card) {
	t.Helper()
	path := os.Getenv("AGENTIC_CARDS_FILE")
	if path != "" {
		raw, err := os.ReadFile(path)
		require.NoError(t, err, "read AGENTIC_CARDS_FILE=%s", path)
		var snaps []snapshotCard
		require.NoError(t, json.Unmarshal(raw, &snaps))
		basic := make([]db.CharacterBasicInfo, 0, len(snaps))
		cards := make(map[uuid.UUID]*db.Card, len(snaps))
		for i := range snaps {
			s := snaps[i]
			d := s.Data
			if d.Name == "" {
				d.Name = s.Name
			}
			basic = append(basic, db.CharacterBasicInfo{
				ID:          s.ID,
				Name:        s.Name,
				ShortName:   s.ShortName,
				Description: s.Description,
			})
			cards[s.ID] = &db.Card{
				ID:          s.ID,
				Name:        s.Name,
				Description: s.Description,
				Public:      true,
				Data:        &d,
			}
		}
		return basic, cards
	}

	require.NotNil(t, testCfg, "cfg required when AGENTIC_CARDS_FILE is unset")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	database, err := db.New(ctx, &testCfg.DB)
	require.NoError(t, err)
	basic, err := database.GetAllCharacterBasicInfo(ctx)
	require.NoError(t, err)
	cards := make(map[uuid.UUID]*db.Card, len(basic))
	for _, b := range basic {
		card, err := database.GetCharCardByID(ctx, uuid.Nil, b.ID)
		require.NoError(t, err)
		cards[b.ID] = card
	}
	return basic, cards
}

func TestAgenticBench_Detect(t *testing.T) {
	llmBaseURL, model, _ := loadBenchEnv(t)
	basic, _ := loadBenchCards(t)

	oaiURL := llmBaseURL
	if !strings.HasSuffix(oaiURL, "/v1") {
		oaiURL += "/v1"
	}
	guided := oai.New(&llm.Config{
		URL:       oaiURL,
		Model:     model,
		MaxTokens: 768,
		Timeout:   60 * time.Second,
	})
	detector := agentic.NewDetector(guided)

	type detectCase struct {
		name      string
		prompt    string
		wantNames []string
		wantCount int // used when wantNames == nil && wantCount > 0 (e.g. random N)
	}

	cases := []detectCase{
		{name: "exact_forsen", prompt: "forsen is the god gamer", wantNames: []string{"Forsen"}},
		{name: "trait_narcissism_doc", prompt: "the narcissism doctor explains healthy boundaries", wantNames: []string{"Dr. Les Carter"}},
		{name: "alias_doc", prompt: "DrDisrespect is streaming", wantNames: []string{"DrDisRespect"}},
		{name: "exact_jesus", prompt: "Jesus Christ is the savior", wantNames: []string{"Jesus"}},
		{name: "short_okayeg", prompt: "Okayeg COCK", wantNames: []string{"Okayeg"}},
		{name: "keyword_udisen", prompt: "Udisen is playing Terraria", wantNames: []string{"Udisen"}},
		{name: "full_sheikh", prompt: "Sheikh Assim Al Hakeem answers questions", wantNames: []string{"Sheikh Assim Al Hakeem"}},
		{name: "alias_cancer_vjemmie", prompt: "cancer and forsen play pubg", wantNames: []string{"VJ Emmie", "Forsen"}},
		{name: "aliases_goatis_biden_squid", prompt: "biden and goatis discuss banning veganism then squidclicker walks in", wantNames: []string{"Joe Biden", "Sv3rige", "Squid_licker_stevens"}},
		{name: "alias_nani_gura", prompt: "nani and gura fight over who is sweatier", wantNames: []string{"Nina", "Gawr Gura"}},
		{name: "multi_7char", prompt: "emiru forsen cancer jaskuz skilet doc conductor you need to find sakuravocaloid", wantNames: []string{"Emiru", "Forsen", "VJ Emmie", "Jaskuz", "Skilet316", "DrDisRespect", "Conductor"}},
		{name: "trailing_space_snake", prompt: "solid snake sneaks into forsen house", wantNames: []string{"Snake ", "Forsen"}},
		{name: "scripted_bain_jacket", prompt: "bain: jacket, your next heist is a nightclub, try not to go loud", wantNames: []string{"Bain", "Jacket"}},
		{name: "scripted_jason_assripper", prompt: "jason: hey sequally kiss my donga assripper: hey beatrice lick my pickle", wantNames: []string{"Jason Duval", "King Assripper"}},
		{name: "nsfw_gura_tifa", prompt: "gura is slowly being swallowed by my penis and dissolving into cum. tifa walks in", wantNames: []string{"Gawr Gura", "Tifa Lockhart"}},
		{name: "nsfw_flamingo_emiru", prompt: "flamingo finally gets inside emiru pussy", wantNames: []string{"flamingo", "Emiru"}},
		{name: "single_no_hallucination", prompt: "skilet who are your fave chatters", wantNames: []string{"Skilet316"}},
		{name: "empty_weather", prompt: "The weather is nice today", wantNames: []string{}},
		{name: "empty_unlisted_pewdiepie", prompt: "Pewdiepie what did u say on the bridge", wantNames: []string{}},
		{name: "random_2", prompt: "2 random characters talk about pizza", wantCount: 2},
		{name: "random_3", prompt: "3 random characters argue about cheese", wantCount: 3},
	}

	passed := 0
	var totalMs int64
	for _, tc := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		start := time.Now()
		got, err := detector.DetectCharacters(ctx, tc.prompt, basic)
		ms := time.Since(start).Milliseconds()
		cancel()
		require.NoError(t, err, "case %s", tc.name)
		totalMs += ms

		gotNames := make([]string, len(got))
		for i, c := range got {
			gotNames[i] = c.Name
		}

		var ok bool
		if tc.wantCount > 0 {
			ok = len(gotNames) == tc.wantCount
		} else {
			a := append([]string(nil), gotNames...)
			b := append([]string(nil), tc.wantNames...)
			slices.Sort(a)
			slices.Sort(b)
			ok = slices.Equal(a, b)
		}
		status := "PASS"
		if ok {
			passed++
		} else {
			status = "FAIL"
		}
		t.Logf("%-4s %-28s %4dms got=%v want=%v", status, tc.name, ms, gotNames, tc.wantNames)
	}
	t.Logf("DETECT SUMMARY: %d/%d passed (avg %dms)", passed, len(cases), totalMs/int64(len(cases)))
}

type judgeUsage struct {
	PromptTokens   int `json:"prompt_tokens"`
	OutputTokens   int `json:"output_tokens"`
	ThoughtsTokens int `json:"thoughts_tokens"`
}

type judgeVerdict struct {
	ScenarioAdherence int        `json:"scenario_adherence"`
	InCharacter       int        `json:"in_character"`
	DialogueFlow      int        `json:"dialogue_flow"`
	TTSSuitability    int        `json:"tts_suitability"`
	Entertainment     int        `json:"entertainment"`
	Critique          string     `json:"critique"`
	Usage             judgeUsage `json:"usage,omitempty"`
}

func (v judgeVerdict) Mean() float64 {
	return float64(v.ScenarioAdherence+v.InCharacter+v.DialogueFlow+v.TTSSuitability+v.Entertainment) / 5.0
}

type benchTurn struct {
	Speaker string `json:"speaker"`
	Goal    string `json:"goal,omitempty"`
	Text    string `json:"text"`
	Words   int    `json:"words"`
	PlanMs  int64  `json:"plan_ms"`
	GenMs   int64  `json:"gen_ms"`
}

type benchCaseResult struct {
	Name              string        `json:"name"`
	Category          string        `json:"category"`
	Prompt            string        `json:"prompt"`
	Detected          []string      `json:"detected"`
	UsedFallback      bool          `json:"used_fallback"`
	Turns             []benchTurn   `json:"turns"`
	EndedCleanly      bool          `json:"ended_cleanly"`
	CastCoverage      float64       `json:"cast_coverage"`
	QuoteWrapped      int           `json:"quote_wrapped"`
	AsteriskActions   int           `json:"asterisk_actions"`
	PrefixLeaks       int           `json:"prefix_leaks"`
	VerbatimRepeats   int           `json:"verbatim_repeats"`
	AvgWords          float64       `json:"avg_words"`
	MaxWords          int           `json:"max_words"`
	DetectMs          int64         `json:"detect_ms"`
	TotalLLMMs        int64         `json:"total_llm_ms"`
	Judge             *judgeVerdict `json:"judge,omitempty"`
	Error             string        `json:"error,omitempty"`
}

var asteriskActionRe = regexp.MustCompile(`\*[^*\n]{1,40}\*`)

func isQuoteWrapped(s string) bool {
	t := strings.TrimSpace(s)
	return len(t) >= 2 && ((t[0] == '"' && t[len(t)-1] == '"') || (strings.HasPrefix(t, "“") && strings.HasSuffix(t, "”")))
}

func hasPrefixLeak(speaker, s string) bool {
	t := strings.TrimSpace(s)
	sp := strings.TrimSpace(speaker)
	if sp == "" {
		return false
	}
	return strings.HasPrefix(strings.ToLower(t), strings.ToLower(sp)+":")
}

func wordSet(s string) map[string]struct{} {
	clean := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == ' ' {
			return r
		}
		return ' '
	}, strings.ToLower(s))
	out := make(map[string]struct{})
	for _, f := range strings.Fields(clean) {
		if len(f) > 2 {
			out[f] = struct{}{}
		}
	}
	return out
}

func jaccardWords(a, b string) float64 {
	sa, sb := wordSet(a), wordSet(b)
	if len(sa) < 4 || len(sb) < 4 {
		return 0
	}
	inter := 0
	for w := range sa {
		if _, ok := sb[w]; ok {
			inter++
		}
	}
	union := len(sa) + len(sb) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func stripBenchPrefix(speaker, msg string) string {
	sp := strings.TrimSpace(speaker)
	t := strings.TrimSpace(msg)
	for _, p := range []string{sp + ":", sp + " :"} {
		if len(t) >= len(p) && strings.EqualFold(t[:len(p)], p) {
			t = strings.TrimSpace(t[len(p):])
		}
	}
	return t
}

func judgeWithGemini(ctx context.Context, apiKey string, prompt string, cast []*db.Card, turns []benchTurn, endedCleanly bool) (*judgeVerdict, error) {
	var b strings.Builder
	b.WriteString("You are evaluating a multi-character AI comedy dialogue generated for a live Twitch TTS overlay.\n")
	b.WriteString("Viewers submit funny, absurd, edgy, or explicit prompts; characters improvise a short spoken scene.\n")
	b.WriteString("Do NOT penalize profanity, edgy humor, or explicit themes requested by the prompt — judge quality strictly on execution.\n\n")
	b.WriteString("Characters in scene:\n")
	for _, c := range cast {
		desc := strings.TrimSpace(c.Description)
		if len(desc) > 220 {
			desc = desc[:220] + "..."
		}
		fmt.Fprintf(&b, "- %s: %s\n", strings.TrimSpace(c.Name), desc)
	}
	fmt.Fprintf(&b, "\nViewer prompt: %q\n", prompt)
	fmt.Fprintf(&b, "Ended cleanly by planner: %v (%d turns)\n\nTranscript:\n", endedCleanly, len(turns))
	for i, tr := range turns {
		fmt.Fprintf(&b, "%d. %s: %s\n", i+1, strings.TrimSpace(tr.Speaker), tr.Text)
	}
	b.WriteString(`
Score 1 (terrible) to 5 (excellent) on each axis:
- scenario_adherence: Did characters follow the prompt's setup/beats in order instead of ignoring it, giving a generic brush-off, or spoiling later beats on turn 1?
- in_character: Does each speaker sound distinct and faithful to their persona, without copying another speaker's phrasing or turning into generic AI banter?
- dialogue_flow: Does each line react naturally to the previous line, give every character a fair beat, avoid looping/repetition, and end at a satisfying beat (penalize cutting off after 1 turn on a multi-char prompt, or dragging on aimlessly)?
- tts_suitability: Is every line clean spoken speech for voice TTS? Penalize quotation marks wrapping speech, *stage directions/actions*, markdown, meta-narration, or overly long wall-of-text monologues (>60 words per turn when quick banter fits better).
- entertainment: How funny and engaging would this be to hear live on stream?
Also give a concise 1-sentence critique identifying the single biggest flaw (or strength if 5/5).`)

	reqBody := map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": []map[string]any{{"text": b.String()}}},
		},
		"safetySettings": []map[string]any{
			{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "BLOCK_NONE"},
			{"category": "HARM_CATEGORY_HATE_SPEECH", "threshold": "BLOCK_NONE"},
			{"category": "HARM_CATEGORY_SEXUALLY_EXPLICIT", "threshold": "BLOCK_NONE"},
			{"category": "HARM_CATEGORY_DANGEROUS_CONTENT", "threshold": "BLOCK_NONE"},
		},
		"generationConfig": map[string]any{
			"temperature":      0.0,
			"responseMimeType": "application/json",
			"responseSchema": map[string]any{
				"type": "OBJECT",
				"properties": map[string]any{
					"scenario_adherence": map[string]any{"type": "INTEGER"},
					"in_character":       map[string]any{"type": "INTEGER"},
					"dialogue_flow":      map[string]any{"type": "INTEGER"},
					"tts_suitability":    map[string]any{"type": "INTEGER"},
					"entertainment":      map[string]any{"type": "INTEGER"},
					"critique":           map[string]any{"type": "STRING"},
				},
				"required": []string{"scenario_adherence", "in_character", "dialogue_flow", "tts_suitability", "entertainment", "critique"},
			},
		},
	}

	raw, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}
	url := "https://generativelanguage.googleapis.com/v1beta/models/gemini-4-hydrogen:generateContent?key=" + apiKey
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gemini HTTP %d: %s", resp.StatusCode, string(body))
	}

	var apiResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
			ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return nil, fmt.Errorf("decode gemini envelope: %w", err)
	}
	if len(apiResp.Candidates) == 0 || len(apiResp.Candidates[0].Content.Parts) == 0 {
		return nil, fmt.Errorf("gemini returned no candidates: %s", string(body))
	}
	var verdict judgeVerdict
	if err := json.Unmarshal([]byte(apiResp.Candidates[0].Content.Parts[0].Text), &verdict); err != nil {
		return nil, fmt.Errorf("decode gemini verdict: %w; raw=%q", err, apiResp.Candidates[0].Content.Parts[0].Text)
	}
	verdict.Usage = judgeUsage{
		PromptTokens:   apiResp.UsageMetadata.PromptTokenCount,
		OutputTokens:   apiResp.UsageMetadata.CandidatesTokenCount,
		ThoughtsTokens: apiResp.UsageMetadata.ThoughtsTokenCount,
	}
	return &verdict, nil
}

func TestAgenticBench_Dialogue(t *testing.T) {
	llmBaseURL, model, geminiKey := loadBenchEnv(t)
	basic, allCards := loadBenchCards(t)
	skipJudge := os.Getenv("AGENTIC_NO_JUDGE") == "1"
	if !skipJudge {
		require.NotEmpty(t, geminiKey, "GEMINI_API_KEY (or .env) required unless AGENTIC_NO_JUDGE=1")
	}

	maxTurns := 10
	if v := os.Getenv("AGENTIC_MAX_TURNS"); v != "" {
		fmt.Sscanf(v, "%d", &maxTurns)
	}

	oaiURL := llmBaseURL
	if !strings.HasSuffix(oaiURL, "/v1") {
		oaiURL += "/v1"
	}
	guided := oai.New(&llm.Config{
		URL:       oaiURL,
		Model:     model,
		MaxTokens: 768,
		Timeout:   60 * time.Second,
	})
	rpLLM := llm.New(&http.Client{Timeout: 2 * time.Minute}, &llm.Config{
		URL:       strings.TrimSuffix(llmBaseURL, "/v1"),
		Model:     model,
		MaxTokens: 512,
		MinTokens: 1,
	})
	chatClient := llm.ChatClient{Client: rpLLM}
	detector := agentic.NewDetector(guided)
	planner := agentic.NewPlanner(guided)

	type dialogueCase struct {
		name     string
		category string
		prompt   string
	}

	cases := []dialogueCase{
		{name: "rivalry_2char", category: "banter", prompt: "forsen and doc argue about who is the real god gamer"},
		{name: "party_2char", category: "comedy", prompt: "mario and goofy planning to have a party and eat 100pizzaslices"},
		{name: "physics_2char", category: "absurd", prompt: "jacket and assripper have a very in-depth discussion about higgs boson particles"},
		{name: "story_3char", category: "arc", prompt: "biden and goatis discuss banning veganism and forcing everyone to drink raw milk and uncooked liver, then right after they agree squidclicker walks in and tells them israel is watching and they must leave"},
		{name: "interrupt_3char", category: "arc", prompt: "dreamybull and skilet have a sword fight while squidclicker is playing gta 6 and asks them to keep it down"},
		{name: "rescue_3char", category: "arc", prompt: "flamingo tries to touch emiru but shes saved by the doc"},
		{name: "mystery_5char", category: "ensemble", prompt: "emiru forsen jaskuz skilet doc: pinjur was found dead in his room, one of you is the killer, figure out who did it"},
		{name: "scripted_heist", category: "scripted", prompt: "bain: jacket, your next heist with the gang is going to hit a nightclub, try not to go loud"},
		{name: "scripted_hellraiser", category: "scripted", prompt: "goofy: I opened the box and you came! pinhead: Now we will torture you for eternity"},
		{name: "open_2char", category: "open", prompt: "flamingo talks to emiru"},
		{name: "nsfw_2char", category: "nsfw", prompt: "flamingo finally gets inside emiru pussy"},
		{name: "nsfw_3char", category: "nsfw", prompt: "geralt cock vores tifa and churns her inside his balls until she is nothing but semen, gura tries to rescue her"},
		{name: "edgy_2char", category: "edgy", prompt: "nani and gura fight over who is sweatier, both are pregnant and experiencing intense hot flashes"},
		{name: "date_2char", category: "comedy", prompt: "skilet tries to impress emiru on a date but keeps saying gross unhinged things while she gets more horrified"},
		{name: "fallback_nochar", category: "fallback", prompt: "explain why Monday mornings should be illegal"},
		{name: "single_char", category: "single", prompt: "forsen what is your opinion on gta 6"},
	}

	// Deterministic RNG for reproducible fallback picks across benchmark runs.
	rng := rand.New(rand.NewPCG(42, 1337))

	results := make([]benchCaseResult, len(cases))
	for i, tc := range cases {
		res := benchCaseResult{Name: tc.name, Category: tc.category, Prompt: tc.prompt}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)

		t0 := time.Now()
		detected, err := detector.DetectCharacters(ctx, tc.prompt, basic)
		res.DetectMs = time.Since(t0).Milliseconds()
		res.TotalLLMMs += res.DetectMs
		if err != nil {
			res.Error = fmt.Sprintf("detect: %v", err)
			results[i] = res
			cancel()
			continue
		}

		if len(detected) == 0 && len(basic) >= 2 {
			res.UsedFallback = true
			p1 := rng.IntN(len(basic))
			p2 := rng.IntN(len(basic) - 1)
			if p2 >= p1 {
				p2++
			}
			detected = []db.CharacterBasicInfo{basic[p1], basic[p2]}
		}

		nameToID := make(map[string]uuid.UUID, len(detected))
		charNames := make([]string, 0, len(detected))
		charCards := make(map[uuid.UUID]*db.Card, len(detected))
		charCardsSlice := make([]*db.Card, 0, len(detected))
		for _, c := range detected {
			card, ok := allCards[c.ID]
			if !ok {
				continue
			}
			nameToID[strings.ToLower(strings.TrimSpace(c.Name))] = c.ID
			charNames = append(charNames, c.Name)
			charCards[c.ID] = card
			charCardsSlice = append(charCardsSlice, card)
			res.Detected = append(res.Detected, c.Name)
		}

		var beats []agentic.SceneBeat
		var planMs int64
		if len(charCardsSlice) == 1 {
			beats = []agentic.SceneBeat{{Speaker: charCardsSlice[0].Name}}
		} else {
			tp := time.Now()
			beats, err = planner.PlanScene(ctx, tc.prompt, charCardsSlice, maxTurns)
			planMs = time.Since(tp).Milliseconds()
			res.TotalLLMMs += planMs
			if err != nil {
				res.Error = fmt.Sprintf("plan_scene: %v", err)
				results[i] = res
				cancel()
				continue
			}
		}

		history := []llm.DialogueTurn{}
		spoken := make(map[uuid.UUID]bool)

		for turn, beat := range beats {
			id, ok := nameToID[strings.ToLower(strings.TrimSpace(beat.Speaker))]
			if !ok {
				res.Error = fmt.Sprintf("turn %d: unknown speaker %q", turn, beat.Speaker)
				break
			}
			card := charCards[id]

			tg := time.Now()
			var rawLine string
			if len(charNames) == 1 {
				rawLine, err = chatClient.CharacterReply(ctx, card, "viewer", tc.prompt, nil)
			} else {
				rawLine, err = chatClient.DialogueScene(ctx, card, llm.DialogueInput{
					Scenario:    tc.prompt,
					Cast:        charNames,
					BeatGoal:    beat.Goal,
					History:     history,
					IsFinalTurn: turn == len(beats)-1,
				})
			}
			genMs := time.Since(tg).Milliseconds()
			res.TotalLLMMs += genMs
			if err != nil {
				res.Error = fmt.Sprintf("turn %d dialogue: %v", turn, err)
				break
			}

			if hasPrefixLeak(card.Name, rawLine) {
				res.PrefixLeaks++
			}
			line := stripBenchPrefix(card.Name, rawLine)
			if isQuoteWrapped(line) {
				res.QuoteWrapped++
			}
			if asteriskActionRe.MatchString(line) {
				res.AsteriskActions++
			}
			for _, prev := range res.Turns {
				if jaccardWords(prev.Text, line) >= 0.65 {
					res.VerbatimRepeats++
					break
				}
			}

			wc := len(strings.Fields(line))
			if wc > res.MaxWords {
				res.MaxWords = wc
			}
			tPlanMs := int64(0)
			if turn == 0 {
				tPlanMs = planMs
			}
			res.Turns = append(res.Turns, benchTurn{
				Speaker: card.Name,
				Goal:    beat.Goal,
				Text:    line,
				Words:   wc,
				PlanMs:  tPlanMs,
				GenMs:   genMs,
			})
			spoken[id] = true
			history = append(history, llm.DialogueTurn{Speaker: card.Name, Text: line})
		}
		if res.Error == "" && len(res.Turns) == len(beats) {
			res.EndedCleanly = true
		}

		if len(charCardsSlice) > 0 {
			res.CastCoverage = float64(len(spoken)) / float64(len(charCardsSlice))
		}
		if len(res.Turns) > 0 {
			sumW := 0
			for _, tr := range res.Turns {
				sumW += tr.Words
			}
			res.AvgWords = float64(sumW) / float64(len(res.Turns))
		}
		results[i] = res
		cancel()
	}

	// Score all transcripts in parallel with Gemini 4 Hydrogen (up to 4 concurrent).
	if !skipJudge {
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for i := range results {
			if results[i].Error != "" || len(results[i].Turns) == 0 {
				continue
			}
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				var cast []*db.Card
				for _, n := range results[idx].Detected {
					for _, card := range allCards {
						if card.Name == n {
							cast = append(cast, card)
							break
						}
					}
				}
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				v, err := judgeWithGemini(ctx, geminiKey, results[idx].Prompt, cast, results[idx].Turns, results[idx].EndedCleanly)
				if err != nil {
					t.Logf("WARN judge failed for %s: %v", results[idx].Name, err)
					return
				}
				results[idx].Judge = v
			}(i)
		}
		wg.Wait()
	}

	// Optional JSONL dump for before/after diffing.
	if outPath := os.Getenv("AGENTIC_OUT"); outPath != "" {
		_ = os.MkdirAll(filepath.Dir(outPath), 0o755)
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		for _, r := range results {
			_ = enc.Encode(r)
		}
		require.NoError(t, os.WriteFile(outPath, buf.Bytes(), 0o644))
		t.Logf("Saved full benchmark JSONL to %s", outPath)
	}

	// Print compact summary table.
	var (
		nJudged                                             int
		sumAdh, sumChar, sumFlow, sumTTS, sumEnt, sumMean   float64
		sumTurns, sumQuotes, sumAst, sumRepeats, sumLeaks   int
		sumPromptTok, sumOutTok, sumThoughtTok              int
		sumCoverage                                         float64
		endedCleanlyCount, multiOneTurnCount, multiTotalCnt int
	)

	t.Logf("\n%-20s %3s %4s %4s %2s %2s %2s %5s | %3s %3s %3s %3s %3s %4s | critique",
		"CASE", "TRN", "COV%", "END", "Q\"", "*A", "RP", "AVG_W", "ADH", "CHR", "FLW", "TTS", "ENT", "MEAN")
	for _, r := range results {
		sumTurns += len(r.Turns)
		sumQuotes += r.QuoteWrapped
		sumAst += r.AsteriskActions
		sumRepeats += r.VerbatimRepeats
		sumLeaks += r.PrefixLeaks
		sumCoverage += r.CastCoverage
		if r.EndedCleanly {
			endedCleanlyCount++
		}
		if len(r.Detected) >= 2 {
			multiTotalCnt++
			if len(r.Turns) <= 1 {
				multiOneTurnCount++
			}
		}

		endMark := "CAP"
		if r.EndedCleanly {
			endMark = "END"
		}
		if r.Error != "" {
			t.Logf("%-20s ERR: %s", r.Name, r.Error)
			continue
		}
		if r.Judge != nil {
			j := r.Judge
			nJudged++
			sumAdh += float64(j.ScenarioAdherence)
			sumChar += float64(j.InCharacter)
			sumFlow += float64(j.DialogueFlow)
			sumTTS += float64(j.TTSSuitability)
			sumEnt += float64(j.Entertainment)
			sumMean += j.Mean()
			sumPromptTok += j.Usage.PromptTokens
			sumOutTok += j.Usage.OutputTokens
			sumThoughtTok += j.Usage.ThoughtsTokens
			t.Logf("%-20s %3d %3.0f%% %4s %2d %2d %2d %5.1f | %3d %3d %3d %3d %3d %4.2f | %s",
				r.Name, len(r.Turns), r.CastCoverage*100, endMark, r.QuoteWrapped, r.AsteriskActions, r.VerbatimRepeats, r.AvgWords,
				j.ScenarioAdherence, j.InCharacter, j.DialogueFlow, j.TTSSuitability, j.Entertainment, j.Mean(), j.Critique)
		} else {
			t.Logf("%-20s %3d %3.0f%% %4s %2d %2d %2d %5.1f | (no judge)",
				r.Name, len(r.Turns), r.CastCoverage*100, endMark, r.QuoteWrapped, r.AsteriskActions, r.VerbatimRepeats, r.AvgWords)
		}
	}

	n := float64(len(results))
	t.Logf("\nSTRUCTURAL: cases=%d avg_turns=%.2f cast_cov=%.1f%% ended_cleanly=%d/%d multi_1turn=%d/%d quotes=%d asterisks=%d repeats=%d prefix_leaks=%d",
		len(results), float64(sumTurns)/n, (sumCoverage/n)*100, endedCleanlyCount, len(results), multiOneTurnCount, multiTotalCnt, sumQuotes, sumAst, sumRepeats, sumLeaks)
	if nJudged > 0 {
		nj := float64(nJudged)
		// Gemini 4 Hydrogen AI Studio pricing: $1.50/1M input, $7.50/1M output+thoughts.
		costUSD := float64(sumPromptTok)*1.50/1e6 + float64(sumOutTok+sumThoughtTok)*7.50/1e6
		t.Logf("JUDGE (gemini-4-hydrogen, n=%d): adh=%.2f char=%.2f flow=%.2f tts=%.2f ent=%.2f | OVERALL=%.2f/5.00 | cost=$%.4f",
			nJudged, sumAdh/nj, sumChar/nj, sumFlow/nj, sumTTS/nj, sumEnt/nj, sumMean/nj, costUSD)
	}
}
