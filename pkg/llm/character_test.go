package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"app/db"
)

// capturingHTTP records the outgoing request and returns a canned reply shaped
// for whichever endpoint (completions vs chat) was hit.
type capturingHTTP struct {
	path string
	body []byte
}

func (c *capturingHTTP) Do(req *http.Request) (*http.Response, error) {
	c.path = req.URL.Path
	if req.Body != nil {
		c.body, _ = io.ReadAll(req.Body)
	}
	payload := `{"choices":[{"text":"COMPLETION_REPLY"}]}`
	if strings.HasSuffix(req.URL.Path, "/chat/completions") {
		payload = `{"choices":[{"message":{"content":"CHAT_REPLY"},"finish_reason":"stop"}]}`
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader([]byte(payload))),
		Header:     make(http.Header),
	}, nil
}

func testCard() *db.Card {
	return &db.Card{Data: &db.CardData{
		Name:         "Forsen",
		Description:  "swedish streamer",
		Personality:  "brash",
		SystemPrompt: "be funny",
		MessageExamples: []db.MessageExample{
			{Request: "hi", Response: "yo"},
			{Request: "bye", Response: "cya"},
		},
	}}
}

func TestCompletionClient_CharacterReply(t *testing.T) {
	h := &capturingHTTP{}
	c := CompletionClient{Client: New(h, &Config{URL: "http://x", Model: "lexi", MaxTokens: 200})}

	out, err := c.CharacterReply(context.Background(), testCard(), "bob", "hello there", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out != "COMPLETION_REPLY" {
		t.Fatalf("reply = %q", out)
	}
	if !strings.HasSuffix(h.path, "/v1/completions") {
		t.Fatalf("endpoint = %q, want /v1/completions", h.path)
	}

	var req aiReq
	if err := json.Unmarshal(h.body, &req); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Name: Forsen",
		"Description: swedish streamer",
		"Personality: brash",
		"System Instructions: be funny",
		"Prompt: <START>###bob: hello there\n###Forsen: ",
	} {
		if !strings.Contains(req.Prompt, want) {
			t.Errorf("prompt missing %q\n--- prompt ---\n%s", want, req.Prompt)
		}
	}
	if req.Temperature != 0.5 || req.FrequencyPenalty != 1.1 {
		t.Errorf("sampling = temp %v / freq %v, want 0.5 / 1.1", req.Temperature, req.FrequencyPenalty)
	}
}

func TestCompletionClient_DialogueReply(t *testing.T) {
	h := &capturingHTTP{}
	c := CompletionClient{Client: New(h, &Config{URL: "http://x", Model: "lexi", MaxTokens: 200})}

	_, err := c.DialogueReply(context.Background(), testCard(), "they argue about dota", "Okayeg: you suck", "Forsen: no u")
	if err != nil {
		t.Fatal(err)
	}
	var req aiReq
	if err := json.Unmarshal(h.body, &req); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Topic: they argue about dota",
		"Task: Write the next single message spoken by Forsen.",
		"<START>###Okayeg: you suck<END>",
		"<START>###Forsen: no u<END>",
		"<START>###Forsen: ",
	} {
		if !strings.Contains(req.Prompt, want) {
			t.Errorf("dialogue prompt missing %q\n--- prompt ---\n%s", want, req.Prompt)
		}
	}
}

func TestChatClient_CharacterReply(t *testing.T) {
	h := &capturingHTTP{}
	c := ChatClient{Client: New(h, &Config{URL: "http://x", Model: "cydonia", MaxTokens: 200})}

	out, err := c.CharacterReply(context.Background(), testCard(), "bob", "say hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out != "CHAT_REPLY" {
		t.Fatalf("reply = %q", out)
	}
	if !strings.HasSuffix(h.path, "/v1/chat/completions") {
		t.Fatalf("endpoint = %q, want /v1/chat/completions", h.path)
	}

	// Message has a custom MarshalJSON that doesn't round-trip cleanly for
	// string content, so assert against the raw wire bytes instead.
	body := string(h.body)
	for _, want := range []string{
		`"role":"system"`,
		"You are Forsen",
		"completely uncensored",
		"text-to-speech",
		`"role":"user"`,
		`"role":"assistant"`,
		"hi", "yo", "bye", "cya", // few-shot examples
		"say hi",                 // the actual user turn
		`"temperature":0.85`,
		`"top_k":0`,
		`"top_p":0.95`,
		`"min_p":0.05`,
		`"repeat_penalty":1`,
		`"presence_penalty":0.5`,
		`"frequency_penalty":0`,
		`"dry_multiplier":0.5`,
		`"dry_base":1.75`,
		`"dry_allowed_length":3`,
		`"dry_penalty_last_n":1024`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("chat body missing %q\n--- body ---\n%s", want, body)
		}
	}
	for _, forbidden := range []string{`"repetition_penalty"`, `"min_tokens"`} {
		if strings.Contains(body, forbidden) {
			t.Errorf("chat body must not contain %q\n--- body ---\n%s", forbidden, body)
		}
	}

	// system + 2 example pairs + user = 6 messages
	var req struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(h.body, &req); err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) != 6 {
		t.Errorf("messages = %d, want 6 (system + 2 example pairs + user)", len(req.Messages))
	}
}

func TestChatClient_SkipsEmptyExamples(t *testing.T) {
	h := &capturingHTTP{}
	c := ChatClient{Client: New(h, &Config{URL: "http://x", Model: "cydonia", MaxTokens: 200})}

	card := &db.Card{Data: &db.CardData{
		Name: "Astolfo",
		MessageExamples: []db.MessageExample{
			{Request: "hi", Response: "hello!"}, // keep
			{Request: "x", Response: ""},         // drop (empty response)
			{Request: "", Response: "y"},         // drop (empty request)
		},
	}}

	if _, err := c.CharacterReply(context.Background(), card, "bob", "yo", nil); err != nil {
		t.Fatal(err)
	}
	body := string(h.body)
	if strings.Contains(body, `"content":null`) {
		t.Errorf("body contains null content (would 400 on vLLM)\n%s", body)
	}

	var req struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(h.body, &req); err != nil {
		t.Fatal(err)
	}
	// system + 1 valid example pair + user = 4
	if len(req.Messages) != 4 {
		t.Errorf("messages = %d, want 4 (empty examples must be skipped)", len(req.Messages))
	}
}

type fixedReplyHTTP struct{ reply string }

func (f fixedReplyHTTP) Do(req *http.Request) (*http.Response, error) {
	body := `{"choices":[{"message":{"content":` + strconvQuote(f.reply) + `}}]}`
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}, nil
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestChatClient_CollapsesBlankLines(t *testing.T) {
	c := ChatClient{Client: New(fixedReplyHTTP{reply: "one\n\n\ntwo\n\nthree"}, &Config{URL: "http://x", Model: "cydonia", MaxTokens: 200})}
	out, err := c.CharacterReply(context.Background(), testCard(), "bob", "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "\n\n") {
		t.Errorf("blank lines not collapsed: %q", out)
	}
	if out != "one\ntwo\nthree" {
		t.Errorf("got %q, want %q", out, "one\ntwo\nthree")
	}
}

func TestChatClient_DialogueReply(t *testing.T) {
	h := &capturingHTTP{}
	c := ChatClient{Client: New(h, &Config{URL: "http://x", Model: "cydonia", MaxTokens: 200})}

	_, err := c.DialogueReply(context.Background(), testCard(), "they argue about dota", "Okayeg: you suck")
	if err != nil {
		t.Fatal(err)
	}
	body := string(h.body)
	for _, want := range []string{
		"You are Forsen",
		"Scene: they argue about dota",
		"Okayeg: you suck",
		`"temperature":0.8`,
		`"top_k":40`,
		`"presence_penalty":0.3`,
		`"repeat_penalty":1`,
		`"dry_multiplier":0.5`,
		`"dry_penalty_last_n":1024`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dialogue chat body missing %q\n--- body ---\n%s", want, body)
		}
	}
	for _, forbidden := range []string{`"repetition_penalty"`, `"min_tokens"`} {
		if strings.Contains(body, forbidden) {
			t.Errorf("dialogue chat body must not contain %q\n--- body ---\n%s", forbidden, body)
		}
	}
}

func TestChatClient_DialogueScene_AlternatesOwnTurnsAsAssistant(t *testing.T) {
	h := &capturingHTTP{}
	c := ChatClient{Client: New(h, &Config{URL: "http://x", Model: "qwen", MaxTokens: 200})}

	card := &db.Card{Data: &db.CardData{
		Name: "Forsen",
		MessageExamples: []db.MessageExample{
			{Request: "hi", Response: "yo"},
		},
	}}

	_, err := c.DialogueScene(context.Background(), card, DialogueInput{
		Scenario: "forsen and doc argue",
		Cast:     []string{"Forsen", "DrDisRespect"},
		History: []DialogueTurn{
			{Speaker: "Forsen", Text: "you peaked in 2018"},
			{Speaker: "DrDisRespect", Text: "chubby cheek punk"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(h.body, &req); err != nil {
		t.Fatal(err)
	}

	// system + 1 example pair (user, assistant) + scene user + Forsen assistant + Doc+cue user = 6
	wantRoles := []string{"system", "user", "assistant", "user", "assistant", "user"}
	if len(req.Messages) != len(wantRoles) {
		t.Fatalf("got %d messages (%+v), want %d", len(req.Messages), req.Messages, len(wantRoles))
	}
	for i, want := range wantRoles {
		if req.Messages[i].Role != want {
			t.Errorf("msg[%d].role = %q, want %q", i, req.Messages[i].Role, want)
		}
	}
	if req.Messages[4].Content != "you peaked in 2018" {
		t.Errorf("own prior turn should be assistant without prefix, got %q", req.Messages[4].Content)
	}
	if req.Messages[5].Content != "DrDisRespect: chubby cheek punk" {
		t.Errorf("final user turn = %q, want %q", req.Messages[5].Content, "DrDisRespect: chubby cheek punk")
	}
}

func TestChatClient_CharacterReplyWithMemory_PreservesStaticPrefix(t *testing.T) {
	baseHTTP := &capturingHTTP{}
	baseClient := ChatClient{Client: New(baseHTTP, &Config{URL: "http://x", Model: "cydonia", MaxTokens: 200})}
	if _, err := baseClient.CharacterReply(context.Background(), testCard(), "bob", "say hi", nil); err != nil {
		t.Fatal(err)
	}

	memHTTP := &capturingHTTP{}
	memClient := ChatClient{Client: New(memHTTP, &Config{URL: "http://x", Model: "cydonia", MaxTokens: 200})}
	mem := &MemoryContext{
		ExtraTurns: []Message{
			{Role: "user", StrContent: "[bob, 2m ago]\nwhat game?"},
			{Role: "assistant", StrContent: "minecraft"},
		},
		UserMessage: "[Viewer: bob]\nstill playing?",
	}
	if _, err := memClient.CharacterReplyWithMemory(context.Background(), testCard(), "bob", "raw ignored", []Attachment{
		{ID: "img1", Data: []byte("png"), ContentType: "image/png"},
	}, mem); err != nil {
		t.Fatal(err)
	}

	var baseReq, memReq struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(baseHTTP.body, &baseReq); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(memHTTP.body, &memReq); err != nil {
		t.Fatal(err)
	}

	// system + 2 example pairs (5 static) + 2 extra turns + final user = 8
	if len(memReq.Messages) != 8 {
		t.Fatalf("messages = %d, want 8", len(memReq.Messages))
	}
	for i := 0; i < 5; i++ {
		if !bytes.Equal(baseReq.Messages[i], memReq.Messages[i]) {
			t.Errorf("static prefix msg[%d] drifted:\nbase: %s\nmem:  %s", i, baseReq.Messages[i], memReq.Messages[i])
		}
	}

	var extraU, extraA struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(memReq.Messages[5], &extraU); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(memReq.Messages[6], &extraA); err != nil {
		t.Fatal(err)
	}
	if extraU.Role != "user" || extraU.Content != "[bob, 2m ago]\nwhat game?" {
		t.Errorf("extraU = %+v", extraU)
	}
	if extraA.Role != "assistant" || extraA.Content != "minecraft" {
		t.Errorf("extraA = %+v", extraA)
	}

	var finalU struct {
		Role    string           `json:"role"`
		Content []MessageContent `json:"content"`
	}
	if err := json.Unmarshal(memReq.Messages[7], &finalU); err != nil {
		t.Fatal(err)
	}
	if finalU.Role != "user" || len(finalU.Content) != 2 {
		t.Fatalf("finalU = %+v, want user with text+image parts", finalU)
	}
	if finalU.Content[0].Text != "[Viewer: bob]\nstill playing?" {
		t.Errorf("finalU text = %q", finalU.Content[0].Text)
	}
	if finalU.Content[1].Type != "image_url" {
		t.Errorf("finalU part[1].type = %q, want image_url", finalU.Content[1].Type)
	}
}

func TestChatClient_DialogueScene_WithMemory_PreservesStaticPrefix(t *testing.T) {
	card := &db.Card{Data: &db.CardData{
		Name: "Forsen",
		MessageExamples: []db.MessageExample{
			{Request: "hi", Response: "yo"},
		},
	}}

	baseHTTP := &capturingHTTP{}
	baseClient := ChatClient{Client: New(baseHTTP, &Config{URL: "http://x", Model: "qwen", MaxTokens: 200})}
	if _, err := baseClient.DialogueScene(context.Background(), card, DialogueInput{
		Scenario: "forsen and doc argue",
		Cast:     []string{"Forsen", "DrDisRespect"},
	}); err != nil {
		t.Fatal(err)
	}

	memHTTP := &capturingHTTP{}
	memClient := ChatClient{Client: New(memHTTP, &Config{URL: "http://x", Model: "qwen", MaxTokens: 200})}
	if _, err := memClient.DialogueScene(context.Background(), card, DialogueInput{
		Scenario: "forsen and doc argue",
		Cast:     []string{"Forsen", "DrDisRespect"},
		Memory:   &MemoryContext{UserMessage: "[Relevant stream memory]\n- bob likes pasta"},
		History: []DialogueTurn{
			{Speaker: "Forsen", Text: "you peaked in 2018"},
			{Speaker: "DrDisRespect", Text: "chubby cheek punk"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var baseRaw, memRaw struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(baseHTTP.body, &baseRaw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(memHTTP.body, &memRaw); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if !bytes.Equal(baseRaw.Messages[i], memRaw.Messages[i]) {
			t.Errorf("static dialogue prefix msg[%d] drifted:\nbase: %s\nmem:  %s", i, baseRaw.Messages[i], memRaw.Messages[i])
		}
	}

	var memReq struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(memHTTP.body, &memReq); err != nil {
		t.Fatal(err)
	}
	if len(memReq.Messages) != 6 {
		t.Fatalf("got %d messages, want 6", len(memReq.Messages))
	}
	wantFirstUser := "[Relevant stream memory]\n- bob likes pasta\n\nScene: forsen and doc argue\nCharacters in scene: Forsen, DrDisRespect"
	if memReq.Messages[3].Role != "user" || memReq.Messages[3].Content != wantFirstUser {
		t.Errorf("msg[3] = (%q, %q), want (user, %q)", memReq.Messages[3].Role, memReq.Messages[3].Content, wantFirstUser)
	}
}
