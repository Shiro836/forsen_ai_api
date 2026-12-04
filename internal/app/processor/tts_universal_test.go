package processor

import (
	"testing"

	"app/db"
	"app/pkg/ai"
	ttsprocessor "app/pkg/tts_processor"
)

func TestUniversalJobsSingLimit(t *testing.T) {
	actions := []ttsprocessor.Action{
		{Text: "one", Filters: []string{"sing:1"}},
		{Text: "two", Filters: []string{"sing"}},
		{Text: "three", Filters: []string{"sing:2", "happy"}},
		{Text: "plain"},
	}

	cases := []struct {
		name  string
		limit *int
		sung  []bool
	}{
		{name: "default is two", limit: nil, sung: []bool{true, true, false, false}},
		{name: "explicit one", limit: ptr(1), sung: []bool{true, false, false, false}},
		{name: "zero is unlimited", limit: ptr(0), sung: []bool{true, true, true, false}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			jobs := (&Service{}).universalJobs(actions, &db.UserSettings{MaxSingCount: tc.limit})
			if len(jobs) != len(tc.sung) {
				t.Fatalf("got %d jobs, want %d", len(jobs), len(tc.sung))
			}
			for i, job := range jobs {
				if job.sing != tc.sung[i] {
					t.Errorf("job %d (%q) sing = %v, want %v", i, job.displayText, job.sing, tc.sung[i])
				}
			}
			if jobs[2].sing == false && jobs[2].ttsText == "three" {
				t.Errorf("over-limit span lost its emotion hint: ttsText = %q", jobs[2].ttsText)
			}
		})
	}
}

func ptr(n int) *int { return &n }

func TestUniversalJobsLanguageStack(t *testing.T) {
	noVoice := func(string) bool { return false }
	noSfx := func(string) bool { return false }
	checkFilter := func(f string) bool {
		return f == "." || ai.IsLanguage(f) || ai.IsEmotion(f) || f == "sing"
	}

	actions := ttsprocessor.ProcessMessage(
		"auto {fr} french {tt} tatar {.} back {.} done {xx} literal {ru}{sing} sung {.}{.}",
		noVoice, checkFilter, noSfx,
	)

	jobs := (&Service{}).universalJobs(actions, &db.UserSettings{})

	type want struct {
		text string
		lang string
		sing bool
	}
	expected := []want{
		{text: "auto ", lang: ""},
		{text: " french ", lang: "fr"},
		{text: " tatar ", lang: "tt"},
		{text: " back ", lang: "fr"},
		{text: " done {xx} literal ", lang: ""},
		{text: " sung ", lang: "", sing: true},
	}

	if len(jobs) != len(expected) {
		t.Fatalf("got %d jobs, want %d", len(jobs), len(expected))
	}
	for i, w := range expected {
		clean, lang := ai.ExtractLanguage(jobs[i].ttsText)
		if clean != w.text || lang != w.lang || jobs[i].sing != w.sing {
			t.Errorf("job %d: got (text=%q, lang=%q, sing=%v), want (text=%q, lang=%q, sing=%v)",
				i, clean, lang, jobs[i].sing, w.text, w.lang, w.sing)
		}
	}
}
